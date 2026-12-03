package netstats

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gochain/gochain/v5/common"
	"github.com/gochain/gochain/v5/crypto"
	"github.com/gochain/gochain/v5/p2p"
	"golang.org/x/net/websocket"
)

func TestParseConfig(t *testing.T) {
	for _, test := range []parseConfigTest{
		{
			flag: "name:secret@host:port",
			exp: Config{
				Name:   "name",
				Secret: "secret",
				URL:    "host:port",
			},
		},
		{
			flag: "Pretty Name:secret@host:port",
			exp: Config{
				Name:   "Pretty Name",
				Secret: "secret",
				URL:    "host:port",
			},
		},
		{
			flag: "GoChain 1,GoChain 4:secret@host:port",
			exp: Config{
				Name:   "GoChain 1,GoChain 4",
				Secret: "secret",
				URL:    "host:port",
			},
		},
		{
			flag: "GoChain 1, GoChain 4:secret@host:port",
			exp: Config{
				Name:   "GoChain 1, GoChain 4",
				Secret: "secret",
				URL:    "host:port",
			},
		},
		{
			flag: ":secret@host:port",
			exp: Config{
				Secret: "secret",
				URL:    "host:port",
			},
		},
		{
			flag: "@host:port",
			exp: Config{
				URL: "host:port",
			},
		},
	} {
		t.Run(test.flag, test.run)
	}

	for _, bad := range []string{
		"no-at-sign",
		",:secret@host:port",
		" , :secret@host:port",
		"   :secret@host:port",
	} {
		if _, err := ParseConfig(bad); err == nil {
			t.Errorf("expected ParseConfig(%q) to fail, got nil", bad)
		}
	}
}

func TestParseNodeNames(t *testing.T) {
	tests := []struct {
		raw  string
		want []string
	}{
		{raw: "", want: []string{""}},
		{raw: "GoChain 1", want: []string{"GoChain 1"}},
		{raw: "GoChain 1,GoChain 4", want: []string{"GoChain 1", "GoChain 4"}},
		{raw: " GoChain 1 , GoChain 4 , ", want: []string{"GoChain 1", "GoChain 4"}},
		{raw: "GoChain 1, GoChain 4, GoChain 1", want: []string{"GoChain 1", "GoChain 4"}},
		{raw: " , , ", want: nil},
	}
	for _, tc := range tests {
		got := parseNodeNames(tc.raw)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("parseNodeNames(%q) = %#v, want %#v", tc.raw, got, tc.want)
		}
	}
}

func TestMultiNameReporterLoginAndLatency(t *testing.T) {
	var (
		mu          sync.Mutex
		hellos      = make(map[string]string) // id -> info.name
		latencies   = make(map[string]bool)
		doneLatCh   = make(chan string, 4)
	)

	mux := http.NewServeMux()
	mux.Handle("/api", websocket.Handler(func(conn *websocket.Conn) {
		defer conn.Close()
		for {
			var msg map[string][]interface{}
			if err := websocket.JSON.Receive(conn, &msg); err != nil {
				return
			}
			emit := msg["emit"]
			if len(emit) < 2 {
				continue
			}
			action, _ := emit[0].(string)
			payload, _ := emit[1].(map[string]interface{})
			switch action {
			case "hello":
				id, _ := payload["id"].(string)
				secret, _ := payload["secret"].(string)
				info, _ := payload["info"].(map[string]interface{})
				infoName, _ := info["name"].(string)
				if secret != "testsecret" {
					return
				}
				mu.Lock()
				hellos[id] = infoName
				mu.Unlock()
				_ = websocket.JSON.Send(conn, map[string][]string{"emit": {"ready"}})
			case "node-ping":
				_ = websocket.JSON.Send(conn, map[string][]interface{}{
					"emit": {"node-pong", map[string]string{"clientTime": "now"}},
				})
			case "latency":
				id, _ := payload["id"].(string)
				mu.Lock()
				latencies[id] = true
				mu.Unlock()
				doneLatCh <- id
			}
		}
	}))
	ts := httptest.NewServer(mux)
	defer ts.Close()

	key, err := crypto.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey failed: %v", err)
	}
	srv := &p2p.Server{
		Config: p2p.Config{
			Name:       "GoChain/test",
			PrivateKey: key,
		},
	}

	wsHost := "ws://" + strings.TrimPrefix(ts.URL, "http://")
	cfg, err := ParseConfig("GoChain 1, GoChain 4:testsecret@" + wsHost)
	if err != nil {
		t.Fatalf("ParseConfig failed: %v", err)
	}
	svc := New(cfg, nil)
	svc.server = srv
	urls := svc.resolveURLs()

	if len(svc.nodes) != 2 || svc.nodes[0] != "GoChain 1" || svc.nodes[1] != "GoChain 4" {
		t.Fatalf("unexpected svc.nodes: %#v", svc.nodes)
	}

	quitCh := make(chan struct{})
	defer close(quitCh)

	var wg sync.WaitGroup
	for _, name := range svc.nodes {
		r := svc.newReporter(name)
		wg.Add(1)
		go func(r *reporter) {
			defer wg.Done()
			conn := r.connect(urls)
			if conn == nil {
				t.Errorf("reporter %q failed to connect", r.node)
				return
			}
			defer conn.Close()
			go r.readLoop(conn)
			if err := r.reportLatency(context.Background(), conn, quitCh); err != nil {
				t.Errorf("reporter %q reportLatency failed: %v", r.node, err)
			}
		}(r)
	}

	seen := make(map[string]bool)
	timeout := time.After(5 * time.Second)
	for len(seen) < 2 {
		select {
		case id := <-doneLatCh:
			seen[id] = true
		case <-timeout:
			t.Fatalf("timed out waiting for latency reports, got %#v", seen)
		}
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	for _, want := range []string{"GoChain 1", "GoChain 4"} {
		if hellos[want] != want {
			t.Errorf("expected hello for %q with info.name=%q, got %q", want, want, hellos[want])
		}
		if !latencies[want] {
			t.Errorf("expected latency report for %q", want)
		}
	}
}

func TestIsSyncing(t *testing.T) {
	tests := []struct {
		current uint64
		highest uint64
		want    bool
	}{
		{current: 0, highest: 0, want: false},
		{current: 100, highest: 0, want: false},
		{current: 100, highest: 100, want: false},
		{current: 101, highest: 100, want: false},
		{current: 99, highest: 100, want: true},
	}
	for _, tc := range tests {
		if got := isSyncing(tc.current, tc.highest); got != tc.want {
			t.Errorf("isSyncing(%d, %d) = %v, want %v", tc.current, tc.highest, got, tc.want)
		}
	}
}

func TestShouldReportBlock(t *testing.T) {
	h1 := common.HexToHash("0x01")
	h2 := common.HexToHash("0x02")
	if !shouldReportBlock(common.Hash{}, h1) {
		t.Error("expected initial block to be reported")
	}
	if shouldReportBlock(h1, h1) {
		t.Error("expected duplicate head block to be skipped")
	}
	if !shouldReportBlock(h1, h2) {
		t.Error("expected new head block to be reported")
	}
}

type parseConfigTest struct {
	flag string
	exp  Config
}

func (test *parseConfigTest) run(t *testing.T) {
	got, err := ParseConfig(test.flag)
	if err != nil {
		t.Error(err)
	} else if got != test.exp {
		t.Errorf("expected %#v but got %#v", test.exp, got)
	}
}
