package ipcheck

import (
	"runtime/debug"
)

var version = "0.3.0"

func init() {
	if vcsVer := getVCSVersion(); vcsVer != "" {
		version = vcsVer
	}
}

func getVCSVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return ""
	}

	var revision string
	var modified bool

	for _, setting := range info.Settings {
		switch setting.Key {
		case "vcs.revision":
			revision = setting.Value
		case "vcs.modified":
			modified = (setting.Value == "true")
		}
	}

	if revision == "" {
		return ""
	}

	shortCommit := revision
	if len(shortCommit) > 7 {
		shortCommit = shortCommit[:7]
	}

	if modified {
		shortCommit += "-dirty"
	}
	return shortCommit
}
