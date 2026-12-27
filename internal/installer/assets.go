package installer

import "fmt"

type Platform struct{ Role, OS, Arch string }

var Platforms = []Platform{
	{"server", "linux", "amd64"}, {"server", "linux", "arm64"},
	{"client", "linux", "amd64"}, {"client", "linux", "arm64"},
	{"client", "darwin", "amd64"}, {"client", "darwin", "arm64"},
	{"client", "windows", "amd64"},
}

func AssetName(version, role, goos, arch string) (string, error) {
	if versionRE.MatchString(version) {
		for _, p := range Platforms {
			if p == (Platform{role, goos, arch}) {
				name, ext := "ocserv-tuner", ".tar.gz"
				if role == "client" {
					name += "-client"
				}
				if goos == "windows" {
					ext = ".zip"
				}
				return name + "-" + version + "-" + goos + "-" + arch + ext, nil
			}
		}
	}
	return "", fmt.Errorf("unsupported platform or version")
}
