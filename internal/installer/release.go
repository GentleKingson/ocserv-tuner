package installer

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const upstream = "GentleKingson/ocserv-pkg"
const maxAsset = 128 << 20

type Artifact struct{ Name, Version, SHA256, Tag, Channel string }

var tagRE = regexp.MustCompile("^([0-9]+[.][0-9]+[.][0-9]+)(-([1-9][0-9]*))?$")

func digest(name string, sums io.Reader) (string, error) {
	raw, e := io.ReadAll(io.LimitReader(sums, 1<<20+1))
	if e != nil || len(raw) > 1<<20 {
		return "", fmt.Errorf("invalid checksum file")
	}
	hash := ""
	for line := range strings.SplitSeq(strings.TrimSpace(string(raw)), "\n") {
		f := strings.Fields(line)
		if len(f) != 2 || len(f[0]) != 64 || strings.ContainsAny(f[1], "/\\") || strings.Contains(f[1], "..") {
			return "", fmt.Errorf("invalid manifest entry")
		}
		if _, e = hex.DecodeString(f[0]); e != nil {
			return "", e
		}
		if strings.TrimPrefix(f[1], "*") == name {
			if hash != "" {
				return "", fmt.Errorf("duplicate asset")
			}
			hash = strings.ToLower(f[0])
		}
	}
	if hash == "" {
		return "", fmt.Errorf("missing %s", name)
	}
	return hash, nil
}
func Resolve(tag, target, arch string, sums io.Reader) (Artifact, error) {
	m := tagRE.FindStringSubmatch(tag)
	if m == nil || (arch != "amd64" && arch != "arm64") || !regexp.MustCompile("^(deb12|deb13|ubuntu(22|24|26)[.]04)$").MatchString(target) {
		return Artifact{}, fmt.Errorf("unsupported tag or platform")
	}
	rev := m[3]
	if rev == "" {
		rev = "1"
	}
	base := m[1] + "-" + rev
	a := Artifact{Name: "ocserv_" + base + "." + target + "_" + arch + ".deb", Version: base + "~" + target, Tag: tag, Channel: "ocserv-pkg"}
	var e error
	a.SHA256, e = digest(a.Name, sums)
	return a, e
}
func fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	req, e := http.NewRequestWithContext(ctx, "GET", url, nil)
	if e != nil {
		return nil, e
	}
	client := http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Scheme != "https" || len(via) > 5 {
			return fmt.Errorf("unsafe redirect")
		}
		return nil
	}}
	res, e := client.Do(req)
	if e != nil {
		return nil, e
	}
	defer res.Body.Close()
	if res.StatusCode != 200 {
		return nil, fmt.Errorf("download %s: %s", req.URL.Path, res.Status)
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if e != nil {
		return nil, e
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("download too large")
	}
	return b, nil
}
func latest(ctx context.Context, repo string) (string, error) {
	b, e := fetch(ctx, "https://api.github.com/repos/"+repo+"/releases/latest", 1<<20)
	if e != nil {
		return "", e
	}
	var r struct {
		Tag               string `json:"tag_name"`
		Draft, Prerelease bool
	}
	if json.Unmarshal(b, &r) != nil || r.Draft || r.Prerelease || r.Tag == "" {
		return "", fmt.Errorf("invalid release")
	}
	return r.Tag, nil
}
func download(ctx context.Context, repo, tag, name string, limit int64) ([]byte, error) {
	return fetch(ctx, "https://github.com/"+repo+"/releases/download/"+tag+"/"+name, limit)
}
func Published(ctx context.Context, tag, target string) (Artifact, error) {
	var e error
	if tag == "" || tag == "latest" {
		tag, e = latest(ctx, upstream)
		if e != nil {
			return Artifact{}, e
		}
	}
	if !tagRE.MatchString(tag) {
		return Artifact{}, fmt.Errorf("invalid release tag")
	}
	b, e := download(ctx, upstream, tag, "SHA256SUMS", 1<<20)
	if e != nil {
		return Artifact{}, e
	}
	return Resolve(tag, target, runtime.GOARCH, strings.NewReader(string(b)))
}
