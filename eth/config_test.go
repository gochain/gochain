package eth

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gochain/gochain/v5/common"
	"github.com/naoina/toml"
)

func TestConfigTOMLMinerSigners(t *testing.T) {
	tomlSettings := toml.Config{
		NormFieldName: func(rt reflect.Type, key string) string {
			return key
		},
		FieldToKey: func(rt reflect.Type, field string) string {
			return field
		},
	}

	addr1 := common.HexToAddress("0x1111111111111111111111111111111111111111")
	addr2 := common.HexToAddress("0x2222222222222222222222222222222222222222")

	// Verify UnmarshalTOML parses MinerSigners from a TOML config file.
	inputTOML := `
Etherbase = "` + addr1.Hex() + `"
MinerSigners = ["` + addr1.Hex() + `", "` + addr2.Hex() + `"]
`
	var out Config
	if err := tomlSettings.Unmarshal([]byte(inputTOML), &out); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}
	if out.Etherbase != addr1 {
		t.Fatalf("Etherbase mismatch: got %s, want %s", out.Etherbase.Hex(), addr1.Hex())
	}
	if len(out.MinerSigners) != 2 || out.MinerSigners[0] != addr1 || out.MinerSigners[1] != addr2 {
		t.Fatalf("MinerSigners mismatch: got %v, want [%s %s]", out.MinerSigners, addr1.Hex(), addr2.Hex())
	}

	// Verify Marshal emits MinerSigners as hex strings (for dumpconfig).
	raw, err := tomlSettings.Marshal(&out)
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	if !strings.Contains(string(raw), "MinerSigners") || !strings.Contains(string(raw), addr2.Hex()) {
		t.Fatalf("expected marshaled TOML to contain MinerSigners and %s, got:\n%s", addr2.Hex(), string(raw))
	}
}
