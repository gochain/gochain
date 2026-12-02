package params

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestEmbeddedBootnodes(t *testing.T) {
	if len(MainnetBootnodes) == 0 {
		t.Fatal("expected non-empty embedded MainnetBootnodes")
	}
	if len(TestnetBootnodes) == 0 {
		t.Fatal("expected non-empty embedded TestnetBootnodes")
	}
	for _, enode := range MainnetBootnodes {
		if !strings.HasPrefix(enode, "enode://") {
			t.Errorf("unexpected mainnet bootnode entry: %q", enode)
		}
		if strings.Contains(enode, "159.65.70.117") {
			t.Errorf("retired dedicated bootnode should not be in MainnetBootnodes: %q", enode)
		}
	}
}

func TestParseBootnodeList(t *testing.T) {
	raw := []byte(`{
		"mainnet": [
			"  enode://a@1.2.3.4:30303  ",
			"",
			"enode://a@1.2.3.4:30303",
			"enode://b@5.6.7.8:30303"
		],
		"testnet": [
			"enode://c@9.10.11.12:30303"
		]
	}`)
	list, err := ParseBootnodeList(raw)
	if err != nil {
		t.Fatalf("ParseBootnodeList failed: %v", err)
	}
	if len(list.Mainnet) != 2 {
		t.Fatalf("expected 2 deduplicated mainnet entries, got %d: %v", len(list.Mainnet), list.Mainnet)
	}
	if list.Mainnet[0] != "enode://a@1.2.3.4:30303" || list.Mainnet[1] != "enode://b@5.6.7.8:30303" {
		t.Fatalf("unexpected mainnet entries: %v", list.Mainnet)
	}
	if len(list.Testnet) != 1 || list.Testnet[0] != "enode://c@9.10.11.12:30303" {
		t.Fatalf("unexpected testnet entries: %v", list.Testnet)
	}

	if _, err := ParseBootnodeList([]byte(`not json`)); err == nil {
		t.Fatal("expected error for invalid JSON")
	}
}

func TestParseBootnodeListCap(t *testing.T) {
	entries := make([]string, maxBootnodesEntries+10)
	for i := range entries {
		entries[i] = fmt.Sprintf(`"enode://%02d@1.2.3.4:30303"`, i)
	}
	raw := []byte(`{"mainnet":[` + strings.Join(entries, ",") + `]}`)
	list, err := ParseBootnodeList(raw)
	if err != nil {
		t.Fatalf("ParseBootnodeList failed: %v", err)
	}
	if len(list.Mainnet) != maxBootnodesEntries {
		t.Fatalf("expected cap at %d entries, got %d", maxBootnodesEntries, len(list.Mainnet))
	}
}

func TestFetchBootnodes(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"mainnet":["enode://one@1.1.1.1:30303"],"testnet":["enode://two@2.2.2.2:30303"]}`))
		}))
		defer srv.Close()

		list, err := FetchBootnodes(context.Background(), srv.URL, srv.Client())
		if err != nil {
			t.Fatalf("FetchBootnodes failed: %v", err)
		}
		if len(list.Mainnet) != 1 || list.Mainnet[0] != "enode://one@1.1.1.1:30303" {
			t.Fatalf("unexpected mainnet: %v", list.Mainnet)
		}
		if len(list.Testnet) != 1 || list.Testnet[0] != "enode://two@2.2.2.2:30303" {
			t.Fatalf("unexpected testnet: %v", list.Testnet)
		}
	})

	t.Run("non-200 status", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Error(w, "nope", http.StatusNotFound)
		}))
		defer srv.Close()

		if _, err := FetchBootnodes(context.Background(), srv.URL, srv.Client()); err == nil {
			t.Fatal("expected error for 404 response")
		}
	})

	t.Run("oversized body", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(strings.Repeat("a", maxBootnodesBodyBytes+10)))
		}))
		defer srv.Close()

		if _, err := FetchBootnodes(context.Background(), srv.URL, srv.Client()); err == nil {
			t.Fatal("expected error for oversized response")
		}
	})

	t.Run("unsupported scheme", func(t *testing.T) {
		if _, err := FetchBootnodes(context.Background(), "file:///etc/passwd", nil); err == nil {
			t.Fatal("expected error for file:// scheme")
		}
	})
}
