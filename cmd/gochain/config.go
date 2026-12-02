// Copyright 2017 The go-ethereum Authors
// This file is part of go-ethereum.
//
// go-ethereum is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// go-ethereum is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with go-ethereum. If not, see <http://www.gnu.org/licenses/>.

package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"reflect"
	"unicode"

	cli "github.com/urfave/cli"

	"github.com/gochain/gochain/v5/cmd/utils"
	"github.com/gochain/gochain/v5/eth"
	"github.com/gochain/gochain/v5/netstats"
	"github.com/gochain/gochain/v5/node"
	"github.com/gochain/gochain/v5/params"
	"github.com/naoina/toml"
)

var (
	dumpConfigCommand = cli.Command{
		Action:      utils.MigrateFlags(dumpConfig),
		Name:        "dumpconfig",
		Usage:       "Show configuration values",
		ArgsUsage:   "",
		Flags:       append(nodeFlags, rpcFlags...),
		Category:    "MISCELLANEOUS COMMANDS",
		Description: `The dumpconfig command shows configuration values.`,
	}

	configFileFlag = cli.StringFlag{
		Name:  "config",
		Usage: "TOML configuration file",
	}
)

// These settings ensure that TOML keys use the same names as Go struct fields.
var tomlSettings = toml.Config{
	NormFieldName: func(rt reflect.Type, key string) string {
		return key
	},
	FieldToKey: func(rt reflect.Type, field string) string {
		return field
	},
	MissingField: func(rt reflect.Type, field string) error {
		link := ""
		if unicode.IsUpper(rune(rt.Name()[0])) && rt.PkgPath() != "main" {
			link = fmt.Sprintf(", see https://godoc.org/%s#%s for available fields", rt.PkgPath(), rt.Name())
		}
		return fmt.Errorf("field '%s' is not defined in %s%s", field, rt.String(), link)
	},
}

type gochainConfig struct {
	Eth      eth.Config
	Node     node.Config
	Netstats netstats.Config
}

func loadConfig(file string, cfg *gochainConfig) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()

	err = tomlSettings.NewDecoder(bufio.NewReader(f)).Decode(cfg)
	// Add file name to errors that have a line number.
	if _, ok := err.(*toml.LineError); ok {
		err = errors.New(file + ", " + err.Error())
	}
	return err
}

func defaultNodeConfig() node.Config {
	cfg := node.DefaultConfig
	cfg.Name = clientIdentifier
	cfg.Version = params.VersionWithCommit(gitCommit)
	cfg.HTTPModules = append(cfg.HTTPModules, "eth")
	cfg.WSModules = append(cfg.WSModules, "eth")
	cfg.IPCPath = "gochain.ipc"
	return cfg
}

func makeConfigNode(ctx *cli.Context) (*node.Node, gochainConfig) {
	return makeConfigNodeWithRemoteBootnodes(ctx, false)
}

func makeConfigNodeWithRemoteBootnodes(ctx *cli.Context, fetchRemoteBootnodes bool) (*node.Node, gochainConfig) {
	// Load defaults.
	cfg := gochainConfig{
		Eth:  eth.DefaultConfig,
		Node: defaultNodeConfig(),
	}

	// Load config file.
	if file := ctx.GlobalString(configFileFlag.Name); file != "" {
		if err := loadConfig(file, &cfg); err != nil {
			utils.Fatalf("%v", err)
		}
	}
	hasConfiguredBootnodes := cfg.Node.P2P.BootstrapNodes != nil

	// Apply flags.
	utils.SetNodeConfig(ctx, &cfg.Node)
	if fetchRemoteBootnodes && !hasConfiguredBootnodes {
		utils.RefreshRemoteBootstrapNodes(ctx, &cfg.Node.P2P)
	}
	stack, err := node.New(&cfg.Node)
	if err != nil {
		utils.Fatalf("Failed to create the protocol stack: %v", err)
	}
	utils.SetEthConfig(ctx, stack, &cfg.Eth)
	if ctx.GlobalIsSet(utils.NetStatsURLFlag.Name) {
		cfg.Netstats, err = netstats.ParseConfig(ctx.GlobalString(utils.NetStatsURLFlag.Name))
		if err != nil {
			utils.Fatalf("Failed to parse netstats flag: %v", err)
		}
	}

	return stack, cfg
}

func makeFullNode(ctx *cli.Context) *node.Node {
	return makeFullNodeWithRemoteBootnodes(ctx, false)
}

func makeLiveNode(ctx *cli.Context) *node.Node {
	return makeFullNodeWithRemoteBootnodes(ctx, true)
}

func makeFullNodeWithRemoteBootnodes(ctx *cli.Context, fetchRemoteBootnodes bool) *node.Node {
	stack, cfg := makeConfigNodeWithRemoteBootnodes(ctx, fetchRemoteBootnodes)
	if ctx.GlobalIsSet(utils.ConstantinopleOverrideFlag.Name) {
		cfg.Eth.ConstantinopleOverride = new(big.Int).SetUint64(ctx.GlobalUint64(utils.ConstantinopleOverrideFlag.Name))
	}
	utils.RegisterEthService(context.TODO(), stack, &cfg.Eth)

	// Add the GoChain Stats daemon if requested.
	if cfg.Netstats.URL != "" {
		utils.RegisterNetStatsService(stack, cfg.Netstats)
	}
	return stack
}

// dumpConfig is the dumpconfig command.
func dumpConfig(ctx *cli.Context) error {
	_, cfg := makeConfigNode(ctx)
	comment := ""

	if cfg.Eth.Genesis != nil {
		cfg.Eth.Genesis = nil
		comment += "# Note: this config doesn't contain the genesis block.\n\n"
	}

	out, err := tomlSettings.Marshal(&cfg)
	if err != nil {
		return err
	}
	io.WriteString(os.Stdout, comment)
	os.Stdout.Write(out)
	return nil
}
