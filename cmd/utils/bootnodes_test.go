package utils

import (
	"context"
	"errors"
	"flag"
	"net"
	"testing"
	"time"

	"github.com/gochain/gochain/v5/p2p"
	"github.com/gochain/gochain/v5/p2p/discover"
	"github.com/gochain/gochain/v5/params"
	"github.com/urfave/cli"
)

const (
	testNodeID1 = "cda189f8a01663e6e0a13bb179d549f213f620368af48239c2485eb5a6e450bdff8ae3752fccc13cb6a76d008f6415fe0852633f4dcfddf5c1a1f74d93187f91"
	testNodeID2 = "a14632d707c85cd4b61cc6a26943b32068f5dcc4f0621e6091fa9856ed0be563aa2f93bd0804f555dc10033a427141e8f51e95284f9a121994fa7d0e211f20d9"
)

func newBootnodeTestContext(t *testing.T, args ...string) *cli.Context {
	t.Helper()
	flags := []cli.Flag{
		BootnodesFlag,
		BootnodesURLFlag,
		BootnodesV4Flag,
		TestnetFlag,
		NoDiscoverFlag,
		DeveloperFlag,
		LocalFlag,
	}
	app := cli.NewApp()
	app.Flags = flags
	set := flag.NewFlagSet("test", flag.ContinueOnError)
	for _, f := range flags {
		f.Apply(set)
	}
	if err := set.Parse(args); err != nil {
		t.Fatalf("failed to parse args %v: %v", args, err)
	}
	return cli.NewContext(app, set, nil)
}

func TestEmbeddedBootnodesParseValid(t *testing.T) {
	for _, raw := range params.MainnetBootnodes {
		if _, err := parseBootstrapNode(context.Background(), raw, nil); err != nil {
			t.Errorf("embedded mainnet bootnode invalid %q: %v", raw, err)
		}
	}
	for _, raw := range params.TestnetBootnodes {
		if _, err := parseBootstrapNode(context.Background(), raw, nil); err != nil {
			t.Errorf("embedded testnet bootnode invalid %q: %v", raw, err)
		}
	}
}

func TestParseBootstrapNodeHostname(t *testing.T) {
	lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "boot1.gochain.io":
			return []net.IPAddr{
				{IP: net.ParseIP("2001:db8::1")},
				{IP: net.ParseIP("5.252.227.201")},
			}, nil
		case "v6only.gochain.io":
			return []net.IPAddr{
				{IP: net.ParseIP("2001:db8::2")},
			}, nil
		default:
			return nil, errors.New("no such host")
		}
	}

	// Prefers IPv4 when both v4 and v6 are returned, and preserves discport.
	n, err := parseBootstrapNode(context.Background(), "enode://"+testNodeID1+"@boot1.gochain.io:30303?discport=30301", lookup)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !n.IP.Equal(net.ParseIP("5.252.227.201")) || n.TCP != 30303 || n.UDP != 30301 {
		t.Fatalf("unexpected resolved node: ip=%v tcp=%d udp=%d", n.IP, n.TCP, n.UDP)
	}

	// Falls back to IPv6 when only IPv6 is returned.
	n6, err := parseBootstrapNode(context.Background(), "enode://"+testNodeID1+"@v6only.gochain.io:30303", lookup)
	if err != nil {
		t.Fatalf("unexpected v6 error: %v", err)
	}
	if !n6.IP.Equal(net.ParseIP("2001:db8::2")) {
		t.Fatalf("unexpected v6 ip: %v", n6.IP)
	}

	// Rejects unresolvable hostnames, incomplete nodes, unspecified IPs, and zero ports.
	for _, bad := range []string{
		"enode://" + testNodeID1 + "@missing.invalid:30303",
		"enode://" + testNodeID1,
		"enode://" + testNodeID1 + "@0.0.0.0:30303",
		"enode://" + testNodeID1 + "@1.2.3.4:0",
		"enode://" + testNodeID1 + "@1.2.3.4:30303?discport=0",
		"not-an-enode",
	} {
		if _, err := parseBootstrapNode(context.Background(), bad, lookup); err == nil {
			t.Errorf("expected error for invalid bootnode %q", bad)
		}
	}
}

func TestParseBootstrapNodesConcurrentWithSharedTimeout(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	lookup := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		started <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		switch host {
		case "host1.gochain.io":
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.1")}}, nil
		case "host2.gochain.io":
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.2")}}, nil
		default:
			return nil, errors.New("unknown host")
		}
	}

	urls := []string{
		"enode://" + testNodeID1 + "@host1.gochain.io:30303",
		"enode://" + testNodeID2 + "@host2.gochain.io:30303",
	}

	done := make(chan []*discover.Node, 1)
	go func() {
		done <- parseBootstrapNodes(context.Background(), urls, lookup)
	}()

	// Both lookups must be running concurrently before release is closed.
	for i := 0; i < 2; i++ {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("expected hostname lookups to run concurrently")
		}
	}
	close(release)

	nodes := <-done
	if len(nodes) != 2 {
		t.Fatalf("expected 2 resolved nodes, got %d", len(nodes))
	}
	if !nodes[0].IP.Equal(net.ParseIP("10.0.0.1")) || !nodes[1].IP.Equal(net.ParseIP("10.0.0.2")) {
		t.Fatalf("expected input order preserved, got %v, %v", nodes[0].IP, nodes[1].IP)
	}

	// Shared parent context timeout cancels all pending lookups together.
	shortCtx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	blockingLookup := func(ctx context.Context, _ string) ([]net.IPAddr, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	timedOut := parseBootstrapNodes(shortCtx, urls, blockingLookup)
	if len(timedOut) != 0 {
		t.Fatalf("expected 0 nodes when shared context times out, got %d", len(timedOut))
	}
}

func TestSetBootstrapNodesWithFetcher(t *testing.T) {
	remoteMainnet := "enode://" + testNodeID1 + "@10.0.0.1:30303"
	remoteTestnet := "enode://" + testNodeID2 + "@10.0.0.2:30303"

	t.Run("uses remote mainnet list when fetch succeeds", func(t *testing.T) {
		var fetchedURL string
		fetcher := func(_ context.Context, rawURL string) (*params.BootnodeList, error) {
			fetchedURL = rawURL
			return &params.BootnodeList{Mainnet: []string{remoteMainnet}}, nil
		}
		ctx := newBootnodeTestContext(t)
		var cfg p2p.Config
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if fetchedURL != params.DefaultBootnodesURL {
			t.Fatalf("expected fetch from %q, got %q", params.DefaultBootnodesURL, fetchedURL)
		}
		if len(cfg.BootstrapNodes) != 1 || cfg.BootstrapNodes[0].String() != remoteMainnet {
			t.Fatalf("unexpected bootnodes: %v", cfg.BootstrapNodes)
		}
	})

	t.Run("uses remote testnet list when --testnet is set", func(t *testing.T) {
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			return &params.BootnodeList{Testnet: []string{remoteTestnet}}, nil
		}
		ctx := newBootnodeTestContext(t, "--testnet")
		var cfg p2p.Config
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if len(cfg.BootstrapNodes) != 1 || cfg.BootstrapNodes[0].String() != remoteTestnet {
			t.Fatalf("unexpected testnet bootnodes: %v", cfg.BootstrapNodes)
		}
	})

	t.Run("falls back to embedded list on fetch error", func(t *testing.T) {
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			return nil, errors.New("network down")
		}
		ctx := newBootnodeTestContext(t)
		var cfg p2p.Config
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if len(cfg.BootstrapNodes) != len(params.MainnetBootnodes) {
			t.Fatalf("expected %d embedded bootnodes, got %d", len(params.MainnetBootnodes), len(cfg.BootstrapNodes))
		}
	})

	t.Run("falls back to embedded list when remote entries are all invalid", func(t *testing.T) {
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			return &params.BootnodeList{Mainnet: []string{"garbage"}}, nil
		}
		ctx := newBootnodeTestContext(t)
		var cfg p2p.Config
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if len(cfg.BootstrapNodes) != len(params.MainnetBootnodes) {
			t.Fatalf("expected %d embedded bootnodes, got %d", len(params.MainnetBootnodes), len(cfg.BootstrapNodes))
		}
	})

	t.Run("disables remote fetch when --bootnodes.url is empty", func(t *testing.T) {
		called := false
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			called = true
			return nil, nil
		}
		ctx := newBootnodeTestContext(t, "--bootnodes.url", "")
		var cfg p2p.Config
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if called {
			t.Fatal("fetcher should not be called when --bootnodes.url is empty")
		}
		if len(cfg.BootstrapNodes) != len(params.MainnetBootnodes) {
			t.Fatalf("expected %d embedded bootnodes, got %d", len(params.MainnetBootnodes), len(cfg.BootstrapNodes))
		}
	})

	t.Run("empty --bootnodes sets empty slice without fetching", func(t *testing.T) {
		called := false
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			called = true
			return nil, nil
		}
		ctx := newBootnodeTestContext(t, "--bootnodes", "")
		var cfg p2p.Config
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if called {
			t.Fatal("fetcher should not be called when --bootnodes is explicitly set")
		}
		if cfg.BootstrapNodes == nil || len(cfg.BootstrapNodes) != 0 {
			t.Fatalf("expected empty non-nil BootstrapNodes slice, got %v", cfg.BootstrapNodes)
		}
	})

	t.Run("explicit --bootnodes overrides remote and deduplicates", func(t *testing.T) {
		called := false
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			called = true
			return nil, nil
		}
		ctx := newBootnodeTestContext(t, "--bootnodes", remoteMainnet+", "+remoteMainnet+", "+remoteTestnet)
		var cfg p2p.Config
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if called {
			t.Fatal("fetcher should not be called when --bootnodes is explicitly set")
		}
		if len(cfg.BootstrapNodes) != 2 {
			t.Fatalf("expected 2 deduplicated bootnodes, got %d", len(cfg.BootstrapNodes))
		}
	})

	t.Run("skips remote fetch when NoDiscovery is true", func(t *testing.T) {
		called := false
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			called = true
			return nil, nil
		}
		ctx := newBootnodeTestContext(t, "--nodiscover")
		cfg := p2p.Config{NoDiscovery: true}
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if called {
			t.Fatal("fetcher should not be called when discovery is disabled")
		}
		if len(cfg.BootstrapNodes) != 0 {
			t.Fatalf("expected no bootnodes when discovery disabled, got %v", cfg.BootstrapNodes)
		}
	})

	t.Run("preserves pre-configured BootstrapNodes from config file", func(t *testing.T) {
		called := false
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			called = true
			return nil, nil
		}
		existing := []*discover.Node{discover.MustParseNode(remoteMainnet)}
		ctx := newBootnodeTestContext(t)
		cfg := p2p.Config{BootstrapNodes: existing}
		setBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if called {
			t.Fatal("fetcher should not be called when BootstrapNodes is already set")
		}
		if len(cfg.BootstrapNodes) != 1 || cfg.BootstrapNodes[0].String() != remoteMainnet {
			t.Fatalf("expected existing BootstrapNodes preserved, got %v", cfg.BootstrapNodes)
		}
	})
}

func TestRefreshRemoteBootstrapNodesWithFetcher(t *testing.T) {
	embeddedNode := discover.MustParseNode("enode://" + testNodeID2 + "@10.0.0.9:30303")
	remoteMainnet := "enode://" + testNodeID1 + "@10.0.0.1:30303"

	t.Run("overwrites pre-populated fallback slice when fetch succeeds", func(t *testing.T) {
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			return &params.BootnodeList{Mainnet: []string{remoteMainnet}}, nil
		}
		ctx := newBootnodeTestContext(t)
		cfg := p2p.Config{BootstrapNodes: []*discover.Node{embeddedNode}}
		refreshRemoteBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if len(cfg.BootstrapNodes) != 1 || cfg.BootstrapNodes[0].String() != remoteMainnet {
			t.Fatalf("expected remote bootnode to replace fallback, got %v", cfg.BootstrapNodes)
		}
	})

	t.Run("preserves existing bootnodes on fetch failure", func(t *testing.T) {
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			return nil, errors.New("timeout")
		}
		ctx := newBootnodeTestContext(t)
		cfg := p2p.Config{BootstrapNodes: []*discover.Node{embeddedNode}}
		refreshRemoteBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if len(cfg.BootstrapNodes) != 1 || cfg.BootstrapNodes[0].ID != embeddedNode.ID {
			t.Fatalf("expected existing bootnodes preserved on fetch error, got %v", cfg.BootstrapNodes)
		}
	})

	t.Run("skips fetch when --bootnodesv4 is set", func(t *testing.T) {
		called := false
		fetcher := func(_ context.Context, _ string) (*params.BootnodeList, error) {
			called = true
			return &params.BootnodeList{Mainnet: []string{remoteMainnet}}, nil
		}
		ctx := newBootnodeTestContext(t, "--bootnodesv4", embeddedNode.String())
		cfg := p2p.Config{BootstrapNodes: []*discover.Node{embeddedNode}}
		refreshRemoteBootstrapNodesWithFetcher(ctx, &cfg, fetcher, nil)

		if called {
			t.Fatal("fetcher should not be called when --bootnodesv4 is set")
		}
		if len(cfg.BootstrapNodes) != 1 || cfg.BootstrapNodes[0].ID != embeddedNode.ID {
			t.Fatalf("expected --bootnodesv4 entry preserved, got %v", cfg.BootstrapNodes)
		}
	})
}
