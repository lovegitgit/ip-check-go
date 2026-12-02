package ipcheck

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync/atomic"
	"time"
)

func runSpeedTest(ctx context.Context, infos []IPInfo, cfg *Config, ctrl *signalController) []IPInfo {
	if !cfg.Speed.Enabled {
		consolePrint("跳过速度测试")
		return infos
	}
	if ctrl != nil {
		ctrl.clearCache()
	}
	consolePrint("准备测试下载速度 ... ...")
	consolePrint(fmt.Sprintf("是否使用user-agent: %v", cfg.Speed.UserAgent))
	if len(infos) > cfg.Speed.IPLimitCount {
		consolePrint(fmt.Sprintf("待测试ip 过多, 当前最大限制数量为%d 个, 压缩中... ...", cfg.Speed.IPLimitCount))
		infos = sampleIPInfos(infos, cfg.Speed.IPLimitCount)
	}
	consolePrint(fmt.Sprintf("正在测试ip 下载速度, 总数为%d", len(infos)))
	var passed []IPInfo
	for idx, info := range infos {
		if ctx.Err() != nil {
			break
		}
		consolePrint(fmt.Sprintf("正在测速第%d/%d个ip: %s:%d %s_%s rtt %.2f ms", idx+1, len(infos), info.ipString(), info.Port, info.Loc, info.Colo, info.RTT))
		fixed := speedSingle(ctx, info, cfg)
		if ctrl != nil {
			ctrl.cache(fixed)
		}
		consolePrint(fixed.infoString())
		if fixed.MaxSpeed >= cfg.Speed.DownloadSpeed && fixed.AvgSpeed >= cfg.Speed.AvgDownloadSpeed {
			passed = append(passed, fixed)
			if cfg.Speed.BetterIPLimit > 0 && len(passed) >= cfg.Speed.BetterIPLimit {
				break
			}
		}
		if ctx.Err() != nil {
			break
		}
	}
	return passed
}

func speedSingle(ctx context.Context, info IPInfo, cfg *Config) IPInfo {
	timeout := durationSeconds(cfg.Speed.Timeout)
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ua := chooseUserAgent(cfg.Speed.UserAgent)

	var (
		size         atomic.Int64
		readErr      atomic.Bool
		startedAt    atomic.Int64 // UnixNano
		downloadDone atomic.Bool
		hasError     atomic.Bool
	)

	go func() {
		defer downloadDone.Store(true)
		resp, err := retryRequest(reqCtx, cfg.Speed.MaxRetry, cfg.Speed.RetryFactor, func() (*http.Response, error) {
			return doPinnedStreamGET(reqCtx, info.IP, info.Port, cfg.Speed.URL, timeout, ua)
		})
		if err != nil {
			if reqCtx.Err() == nil {
				hasError.Store(true)
			}
			if cfg.Speed.PrintErr {
				consolePrint(fmt.Sprintf("speed test for %s encounters error %v", info.simpleInfo(), err))
			}
			return
		}
		defer resp.Body.Close()

		buf := make([]byte, 64*1024)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				if startedAt.Load() == 0 {
					startedAt.Store(time.Now().UnixNano())
				}
				size.Add(int64(n))
			}
			if reqCtx.Err() != nil {
				return
			}
			if err != nil {
				if err != io.EOF {
					if reqCtx.Err() == nil {
						readErr.Store(true)
						hasError.Store(true)
					}
				}
				return
			}
		}
	}()

	originalStart := time.Now()
	start := originalStart
	var oldSize int64
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()

	finalize := func() IPInfo {
		return finalizeSpeed(info, ctx.Err() != nil, hasError.Load(), cfg)
	}

	for {
		select {
		case <-ctx.Done():
			return finalize()
		case <-ticker.C:
			end := time.Now()
			curSize := size.Load()
			if curSize == 0 {
				if end.Sub(start) >= 900*time.Millisecond {
					if cfg.Speed.FastCheck && end.Sub(originalStart) > durationSeconds(cfg.Speed.DownloadTime*0.5) {
						cancel()
						return finalize()
					}
					start = end
				}
				if downloadDone.Load() {
					return finalize()
				}
				continue
			}

			realStartUnix := startedAt.Load()
			if realStartUnix == 0 {
				if downloadDone.Load() {
					return finalize()
				}
				continue
			}
			realStart := time.Unix(0, realStartUnix)
			if oldSize == 0 && start.Before(realStart) {
				start = realStart
			}

			if end.Sub(start) >= 900*time.Millisecond {
				freezeEnd := end
				freezeSize := curSize
				speedNow := int(float64(freezeSize-oldSize) / freezeEnd.Sub(start).Seconds() / 1024)
				if oldSize > 0 && info.AvgSpeed > 0 && speedNow < info.AvgSpeed/3 &&
					!downloadDone.Load() &&
					freezeEnd.Sub(start) < 1800*time.Millisecond &&
					freezeEnd.Sub(realStart) < durationSeconds(cfg.Speed.DownloadTime) {
					continue
				}
				avgSpeed := speedNow
				if freezeEnd.Sub(realStart) > 900*time.Millisecond {
					avgSpeed = int(float64(freezeSize) / freezeEnd.Sub(realStart).Seconds() / 1024)
				}
				consoleRefresh("  当前下载速度(cur/avg)为: %d/%d kB/s", speedNow, avgSpeed)
				if speedNow > info.MaxSpeed {
					info.MaxSpeed = speedNow
				}
				info.AvgSpeed = avgSpeed
				start = freezeEnd
				oldSize = freezeSize

				if cfg.Speed.FastCheck && freezeEnd.Sub(realStart) > durationSeconds(cfg.Speed.DownloadTime*0.5) {
					if info.MaxSpeed < cfg.Speed.DownloadSpeed/2 || info.AvgSpeed < int(float64(cfg.Speed.AvgDownloadSpeed)*0.77) {
						cancel()
						return finalize()
					}
				}
				if freezeEnd.Sub(realStart) > durationSeconds(cfg.Speed.DownloadTime) {
					cancel()
					return finalize()
				}
			}

			if downloadDone.Load() {
				return finalize()
			}
		}
	}
}

func finalizeSpeed(info IPInfo, interrupted bool, hasError bool, cfg *Config) IPInfo {
	if info.MaxSpeed == -1 {
		info.MaxSpeed = 0
	}
	if info.AvgSpeed == -1 {
		info.AvgSpeed = 0
	}
	if hasError && cfg.Speed.RemoveErrIP {
		info.MaxSpeed = 0
		info.AvgSpeed = 0
	}
	isSpeedOk := info.MaxSpeed >= cfg.Speed.DownloadSpeed && info.AvgSpeed >= cfg.Speed.AvgDownloadSpeed
	if isSpeedOk && (interrupted || (hasError && !cfg.Speed.RemoveErrIP)) {
		info.STTestTag = "*"
	}
	return info
}
