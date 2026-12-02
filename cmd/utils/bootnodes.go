package utils

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gochain/gochain/v5/log"
	"github.com/gochain/gochain/v5/p2p"
	"github.com/gochain/gochain/v5/p2p/discover"
	"github.com/gochain/gochain/v5/params"
	"github.com/urfave/cli"
)

const (
	bootnodesFetchTimeout        = 5 * time.Second
	bootnodeLookupTimeout        = 5 * time.Second
	maxConcurrentBootnodeLookups = 8
)

// BootnodesURLFlag configures the remote JSON URL for fetching default bootstrap nodes.
var BootnodesURLFlag = cli.StringFlag{
	Name:  "bootnodes.url",
	Usage: "URL to a JSON file of P2P bootstrap enodes (empty string disables remote fetch)",
	Value: params.DefaultBootnodesURL,
}

type bootnodeFetcher func(ctx context.Context, rawURL string) (*params.BootnodeList, error)
type ipLookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)

func defaultBootnodeFetcher(ctx context.Context, rawURL string) (*params.BootnodeList, error) {
	return params.FetchBootnodes(ctx, rawURL, nil)
}

func defaultIPLookup(ctx context.Context, host string) ([]net.IPAddr, error) {
	return net.DefaultResolver.LookupIPAddr(ctx, host)
}

// setBootstrapNodes populates cfg.BootstrapNodes synchronously from CLI flags
// or embedded defaults without making network requests. Live nodes call
// RefreshRemoteBootstrapNodes before starting P2P networking.
func setBootstrapNodes(ctx *cli.Context, cfg *p2p.Config) {
	setBootstrapNodesWithFetcher(ctx, cfg, nil, defaultIPLookup)
}

// RefreshRemoteBootstrapNodes attempts to fetch the live bootnode list from
// --bootnodes.url and replace cfg.BootstrapNodes if valid entries are returned.
// It is a no-op if --bootnodes/--bootnodesv4 was passed, discovery is disabled,
// or --bootnodes.url is empty. Callers should skip it when BootstrapNodes was
// already configured via a TOML config file.
func RefreshRemoteBootstrapNodes(ctx *cli.Context, cfg *p2p.Config) {
	refreshRemoteBootstrapNodesWithFetcher(ctx, cfg, defaultBootnodeFetcher, defaultIPLookup)
}

func refreshRemoteBootstrapNodesWithFetcher(ctx *cli.Context, cfg *p2p.Config, fetchFn bootnodeFetcher, lookupFn ipLookupFunc) {
	if ctx.GlobalIsSet(BootnodesFlag.Name) || ctx.GlobalIsSet(BootnodesV4Flag.Name) || cfg.NoDiscovery {
		return
	}
	bootnodesURL := params.DefaultBootnodesURL
	if ctx.GlobalIsSet(BootnodesURLFlag.Name) {
		bootnodesURL = strings.TrimSpace(ctx.GlobalString(BootnodesURLFlag.Name))
	}
	if bootnodesURL == "" || fetchFn == nil {
		return
	}
	fetchCtx, cancel := context.WithTimeout(context.Background(), bootnodesFetchTimeout)
	list, err := fetchFn(fetchCtx, bootnodesURL)
	cancel()
	if err != nil {
		log.Warn("Failed to fetch remote bootnodes, using built-in list", "url", bootnodesURL, "err", err)
		return
	}
	remoteURLs := list.Mainnet
	if ctx.GlobalBool(TestnetFlag.Name) {
		remoteURLs = list.Testnet
	}
	remoteNodes := parseBootstrapNodes(context.Background(), remoteURLs, lookupFn)
	if len(remoteNodes) == 0 {
		log.Warn("Remote bootnodes list contained no valid entries, using built-in list", "url", bootnodesURL)
		return
	}
	log.Info("Loaded bootnodes from remote URL", "url", bootnodesURL, "count", len(remoteNodes))
	cfg.BootstrapNodes = remoteNodes
}

func setBootstrapNodesWithFetcher(ctx *cli.Context, cfg *p2p.Config, fetchFn bootnodeFetcher, lookupFn ipLookupFunc) {
	// Explicit CLI flags always win and never trigger a remote fetch.
	switch {
	case ctx.GlobalIsSet(BootnodesFlag.Name):
		raw := ctx.GlobalString(BootnodesFlag.Name)
		cfg.BootstrapNodes = parseBootstrapNodes(context.Background(), splitBootnodeFlag(raw), lookupFn)
		return
	case ctx.GlobalIsSet(BootnodesV4Flag.Name):
		raw := ctx.GlobalString(BootnodesV4Flag.Name)
		cfg.BootstrapNodes = parseBootstrapNodes(context.Background(), splitBootnodeFlag(raw), lookupFn)
		return
	case cfg.BootstrapNodes != nil:
		return // already set (e.g. via TOML config), don't apply defaults.
	case cfg.NoDiscovery:
		return // discovery disabled (--nodiscover, --dev, --local); skip defaults/fetch.
	}

	fallbackURLs := params.MainnetBootnodes
	if ctx.GlobalBool(TestnetFlag.Name) {
		fallbackURLs = params.TestnetBootnodes
	}
	cfg.BootstrapNodes = parseBootstrapNodes(context.Background(), fallbackURLs, lookupFn)
	refreshRemoteBootstrapNodesWithFetcher(ctx, cfg, fetchFn, lookupFn)
}

func splitBootnodeFlag(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	return strings.Split(raw, ",")
}

func parseBootstrapNodes(ctx context.Context, urls []string, lookupFn ipLookupFunc) []*discover.Node {
	entries := make([]string, 0, len(urls))
	for _, raw := range urls {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			entries = append(entries, trimmed)
		}
	}
	if len(entries) == 0 {
		return []*discover.Node{}
	}

	// Share a single timeout budget across all entries and resolve concurrently
	// so slow or failing DNS lookups cannot accumulate sequentially.
	lookupCtx, cancel := context.WithTimeout(ctx, bootnodeLookupTimeout)
	defer cancel()

	type parseResult struct {
		node *discover.Node
		err  error
	}
	results := make([]parseResult, len(entries))
	sem := make(chan struct{}, maxConcurrentBootnodeLookups)
	var wg sync.WaitGroup
	for i, raw := range entries {
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int, enode string) {
			defer wg.Done()
			defer func() { <-sem }()
			n, err := parseBootstrapNode(lookupCtx, enode, lookupFn)
			results[idx] = parseResult{node: n, err: err}
		}(i, raw)
	}
	wg.Wait()

	nodes := make([]*discover.Node, 0, len(entries))
	seen := make(map[discover.NodeID]struct{}, len(entries))
	for i, res := range results {
		if res.err != nil {
			log.Error("Bootstrap URL invalid", "enode", entries[i], "err", res.err)
			continue
		}
		if _, dup := seen[res.node.ID]; dup {
			continue
		}
		seen[res.node.ID] = struct{}{}
		nodes = append(nodes, res.node)
	}
	return nodes
}

// parseBootstrapNode parses a complete enode URL, resolving DNS hostnames when
// the host portion is not a literal IP address.
func parseBootstrapNode(ctx context.Context, rawurl string, lookupFn ipLookupFunc) (*discover.Node, error) {
	node, err := discover.ParseNode(rawurl)
	if err != nil {
		resolved, rerr := resolveEnodeHostname(ctx, rawurl, lookupFn)
		if rerr != nil {
			return nil, rerr
		}
		node, err = discover.ParseNode(resolved)
		if err != nil {
			return nil, err
		}
	}
	if err := validateBootstrapNode(node); err != nil {
		return nil, err
	}
	return node, nil
}

func resolveEnodeHostname(ctx context.Context, rawurl string, lookupFn ipLookupFunc) (string, error) {
	u, err := url.Parse(rawurl)
	if err != nil {
		return "", err
	}
	if u.Scheme != "enode" {
		return "", errors.New("invalid URL scheme, want \"enode\"")
	}
	if u.User == nil {
		return "", errors.New("does not contain node ID")
	}
	host, port, err := net.SplitHostPort(u.Host)
	if err != nil {
		return "", fmt.Errorf("invalid host: %v", err)
	}
	if host == "" {
		return "", errors.New("empty host")
	}
	if net.ParseIP(host) != nil {
		// Already an IP address; return original so discover.ParseNode reports its exact error.
		return rawurl, nil
	}
	if lookupFn == nil {
		return "", errors.New("DNS lookup unavailable")
	}
	lookupCtx, cancel := context.WithTimeout(ctx, bootnodeLookupTimeout)
	defer cancel()
	addrs, err := lookupFn(lookupCtx, host)
	if err != nil {
		return "", fmt.Errorf("failed to resolve host %q: %w", host, err)
	}
	var chosen net.IP
	for _, a := range addrs {
		if ip4 := a.IP.To4(); ip4 != nil {
			chosen = ip4
			break
		}
		if chosen == nil && len(a.IP) > 0 {
			chosen = a.IP
		}
	}
	if chosen == nil {
		return "", fmt.Errorf("no IP addresses found for host %q", host)
	}
	u.Host = net.JoinHostPort(chosen.String(), port)
	return u.String(), nil
}

// validateBootstrapNode enforces the same completeness checks as discover.Table.setFallbackNodes
// so a bad bootnode entry is skipped rather than causing P2P server startup to fail.
func validateBootstrapNode(n *discover.Node) error {
	if n.Incomplete() {
		return errors.New("incomplete node")
	}
	if n.UDP == 0 {
		return errors.New("missing UDP port")
	}
	if n.TCP == 0 {
		return errors.New("missing TCP port")
	}
	if n.IP.IsMulticast() || n.IP.IsUnspecified() {
		return errors.New("invalid IP (multicast/unspecified)")
	}
	if _, err := n.ID.Pubkey(); err != nil {
		return err
	}
	return nil
}
