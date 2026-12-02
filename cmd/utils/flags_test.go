package utils

import (
	"flag"
	"io/ioutil"
	"os"
	"testing"

	"github.com/gochain/gochain/v5/accounts/keystore"
	"github.com/gochain/gochain/v5/eth"
	"github.com/urfave/cli"
)

func TestSetMinerSigners(t *testing.T) {
	dir, err := ioutil.TempDir("", "gochain-flags-test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(dir)

	ks := keystore.NewKeyStore(dir, keystore.LightScryptN, keystore.LightScryptP)
	acc0, err := ks.NewAccount("pass0")
	if err != nil {
		t.Fatalf("failed to create account 0: %v", err)
	}
	acc1, err := ks.NewAccount("pass1")
	if err != nil {
		t.Fatalf("failed to create account 1: %v", err)
	}

	app := cli.NewApp()
	app.Flags = []cli.Flag{MinerSignersFlag}
	set := flag.NewFlagSet("test", flag.ContinueOnError)
	MinerSignersFlag.Apply(set)
	arg := "0, " + acc1.Address.Hex() + ", 0"
	if err := set.Parse([]string{"--miner.signers", arg}); err != nil {
		t.Fatalf("failed to parse flag: %v", err)
	}
	ctx := cli.NewContext(app, set, nil)

	var cfg eth.Config
	setMinerSigners(ctx, ks, &cfg)

	if len(cfg.MinerSigners) != 2 {
		t.Fatalf("expected 2 deduplicated signers, got %d: %v", len(cfg.MinerSigners), cfg.MinerSigners)
	}
	if cfg.MinerSigners[0] != acc0.Address || cfg.MinerSigners[1] != acc1.Address {
		t.Fatalf("unexpected signers order/values: got %v, want [%s %s]", cfg.MinerSigners, acc0.Address.Hex(), acc1.Address.Hex())
	}
	if cfg.Etherbase != acc0.Address {
		t.Fatalf("expected Etherbase to default to first signer %s, got %s", acc0.Address.Hex(), cfg.Etherbase.Hex())
	}

	for _, bad := range []string{"", " , ", "0x0000000000000000000000000000000000000000", "not-an-address"} {
		if _, err := parseMinerSigners(ks, bad); err == nil {
			t.Errorf("expected parseMinerSigners(%q) to fail", bad)
		}
	}
}
