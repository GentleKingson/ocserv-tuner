package installer

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func TestRetainedService(t *testing.T) {
	pub, priv, e := ed25519.GenerateKey(nil)
	if e != nil {
		t.Fatal(e)
	}
	asset := "ocserv-tuner-v1.0.0-linux-amd64.tar.gz"
	b := []byte(checksum([]byte("ok")) + "  " + asset + "\n")
	sig := ed25519.Sign(priv, b)
	if VerifyUpdate(pub, b, sig, asset, strings.NewReader("ok")) != nil {
		t.Fatal("valid")
	}
	sig[0] ^= 1
	if VerifyUpdate(pub, b, sig, asset, strings.NewReader("ok")) == nil || canRemove(true, false) == nil || canRemove(false, true) == nil {
		t.Fatal("unsafe removal or signature")
	}
}
