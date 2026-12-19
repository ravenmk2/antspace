package credentials

import (
	"strings"
	"testing"
)

func TestSecretFileValidation(t *testing.T) {
	m := Material{FileName: "配置.yaml", File: make([]byte, MaxFileSize)}
	if m.Validate(SecretFile, "") != nil || m.Validate(SecretFile, "account") == nil || m.Validate(Secret, "") == nil {
		t.Fatal("wrong file or identifier validation")
	}
	for _, name := range []string{"", " ", ".", "..", "../config", `dir\name`, "a\x00b", "x\ny", strings.Repeat("文", 256)} {
		if (Material{FileName: name, File: []byte{0}}).Validate(SecretFile, "") == nil {
			t.Error("accepted invalid filename", name)
		}
	}
	for _, bad := range []Material{{FileName: "config"}, {FileName: "config", File: make([]byte, MaxFileSize+1)}, {FileName: "config", File: []byte{1}, Passphrase: "extra"}, {FileName: "config", File: []byte{1}, Value: "extra"}} {
		if bad.Validate(SecretFile, "") == nil {
			t.Error("accepted invalid material")
		}
	}
}
