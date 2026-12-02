// Copyright 2015 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package params

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// DefaultBootnodesURL is the raw GitHub URL from which nodes fetch the live
	// bootstrap node list on startup, falling back to the embedded bootnodes.json.
	DefaultBootnodesURL = "https://raw.githubusercontent.com/gochain/gochain/master/params/bootnodes.json"

	bootnodesFetchTimeout = 5 * time.Second
	maxBootnodesBodyBytes = 64 * 1024 // 64 KiB
	maxBootnodesEntries   = 64
)

//go:embed bootnodes.json
var embeddedBootnodesJSON []byte

// BootnodeList holds the P2P bootstrap enode URLs for GoChain networks.
type BootnodeList struct {
	Mainnet []string `json:"mainnet"`
	Testnet []string `json:"testnet"`
}

// MainnetBootnodes are the embedded fallback enode URLs of the P2P bootstrap
// nodes running on the GoChain main network.
var MainnetBootnodes []string

// TestnetBootnodes are the embedded fallback enode URLs of the P2P bootstrap
// nodes running on the GoChain test network.
var TestnetBootnodes []string

func init() {
	list, err := ParseBootnodeList(embeddedBootnodesJSON)
	if err != nil {
		panic(fmt.Sprintf("invalid embedded params/bootnodes.json: %v", err))
	}
	MainnetBootnodes = list.Mainnet
	TestnetBootnodes = list.Testnet
}

// ParseBootnodeList decodes and sanitizes a bootnodes.json payload.
func ParseBootnodeList(data []byte) (*BootnodeList, error) {
	var list BootnodeList
	if err := json.Unmarshal(data, &list); err != nil {
		return nil, err
	}
	list.Mainnet = sanitizeBootnodeURLs(list.Mainnet)
	list.Testnet = sanitizeBootnodeURLs(list.Testnet)
	return &list, nil
}

func sanitizeBootnodeURLs(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		trimmed := strings.TrimSpace(entry)
		if trimmed == "" {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
		if len(out) >= maxBootnodesEntries {
			break
		}
	}
	return out
}

// FetchBootnodes downloads and parses a BootnodeList JSON document from rawURL.
// If client is nil, a default HTTP client with a short timeout is used.
func FetchBootnodes(ctx context.Context, rawURL string, client *http.Client) (*BootnodeList, error) {
	parsedURL, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid bootnodes URL: %w", err)
	}
	if parsedURL.Scheme != "https" && parsedURL.Scheme != "http" {
		return nil, fmt.Errorf("unsupported bootnodes URL scheme %q", parsedURL.Scheme)
	}
	if client == nil {
		client = &http.Client{Timeout: bootnodesFetchTimeout}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "GoChain/"+Version)

	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("unexpected HTTP status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBootnodesBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxBootnodesBodyBytes {
		return nil, fmt.Errorf("bootnodes response exceeds %d bytes", maxBootnodesBodyBytes)
	}
	return ParseBootnodeList(body)
}
