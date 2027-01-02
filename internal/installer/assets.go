package installer

import "fmt"

type Platform struct{ OS, Arch string }

var Platforms = []Platform{
	{"linux", "amd64"},
	{"linux", "arm64"},
}

func AssetName(version, goos, arch string) (string, error) {
	if versionRE.MatchString(version) {
		for _, p := range Platforms {
			if p == (Platform{goos, arch}) {
				return "ocserv-tuner-" + version + "-" + goos + "-" + arch + ".tar.gz", nil
			}
		}
	}
	return "", fmt.Errorf("unsupported platform or version")
}
