package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

func language(explicit, path string) (bool, error) {
	if explicit == "" {
		if path == "" {
			path = "/etc/ocserv-tuner/config.json"
		}
		f, err := os.Open(path)
		if err == nil {
			defer f.Close()
			var cfg struct {
				Lang string `json:"lang"`
			}
			data, err := io.ReadAll(io.LimitReader(f, 65537))
			if err != nil {
				return false, err
			}
			if len(data) > 65536 {
				return false, fmt.Errorf("oversized configuration")
			}
			dec := json.NewDecoder(strings.NewReader(string(data)))
			dec.DisallowUnknownFields()
			if err = dec.Decode(&cfg); err != nil {
				return false, err
			}
			if dec.Decode(new(any)) != io.EOF {
				return false, fmt.Errorf("invalid config trailer")
			}
			explicit = cfg.Lang
		} else if !errors.Is(err, os.ErrNotExist) || path != "/etc/ocserv-tuner/config.json" {
			return false, err
		}
	}
	switch explicit {
	case "zh-CN", "zh":
		return true, nil
	case "en":
		return false, nil
	case "":
	default:
		return false, fmt.Errorf("unsupported language %q", explicit)
	}
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			return strings.HasPrefix(v, "zh"), nil
		}
	}
	return false, nil
}

func msg(zh bool, en, cn string) string {
	if zh {
		return cn
	}
	return en
}
