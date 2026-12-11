package eth

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gochain/gochain/v5/common"
	"github.com/gochain/gochain/v5/eth/downloader"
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

func TestSanitizeMinerSigners(t *testing.T) {
	addr1 := common.HexToAddress("0x1111111111111111111111111111111111111111")
	addr2 := common.HexToAddress("0x2222222222222222222222222222222222222222")

	// Empty configuration returns nil without error.
	got, err := sanitizeMinerSigners(nil)
	if err != nil || len(got) != 0 {
		t.Fatalf("expected nil, nil for empty config, got %v, %v", got, err)
	}

	// Valid entries are deduplicated while preserving order.
	got, err = sanitizeMinerSigners([]common.Address{addr1, addr2, addr1})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 || got[0] != addr1 || got[1] != addr2 {
		t.Fatalf("unexpected sanitized signers: got %v, want [%s %s]", got, addr1.Hex(), addr2.Hex())
	}

	// Zero-only or mixed-with-zero configurations are rejected consistently with CLI validation.
	for _, invalid := range [][]common.Address{
		{{}},
		{{}, {}},
		{addr1, {}},
	} {
		if _, err := sanitizeMinerSigners(invalid); err == nil {
			t.Errorf("expected error for MinerSigners=%v, got nil", invalid)
		}
		if _, err := New(nil, &Config{SyncMode: downloader.FullSync, MinerSigners: invalid}); err == nil {
			t.Errorf("expected eth.New to reject MinerSigners=%v, got nil", invalid)
		}
	}
}

func TestDefaultRPCTxFeeCap(t *testing.T) {
	if DefaultConfig.RPCTxFeeCap != 50000 {
		t.Fatalf("DefaultConfig.RPCTxFeeCap = %v, want 50000", DefaultConfig.RPCTxFeeCap)
	}
}
