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

package rpc

import (
	"bufio"
	"bytes"
	"io"
	"io/ioutil"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServerRegisterName(t *testing.T) {
	server := NewServer()
	service := new(testService)

	if err := server.RegisterName("test", service); err != nil {
		t.Fatalf("%v", err)
	}

	if len(server.services.services) != 2 {
		t.Fatalf("Expected 2 service entries, got %d", len(server.services.services))
	}

	svc, ok := server.services.services["test"]
	if !ok {
		t.Fatalf("Expected service calc to be registered")
	}

	wantCallbacks := 9
	if len(svc.callbacks) != wantCallbacks {
		t.Errorf("Expected %d callbacks for service 'service', got %d", wantCallbacks, len(svc.callbacks))
	}
}

func TestServer(t *testing.T) {
	files, err := ioutil.ReadDir("testdata")
	if err != nil {
		t.Fatal("where'd my testdata go?")
	}
	for _, f := range files {
		if f.IsDir() || strings.HasPrefix(f.Name(), ".") {
			continue
		}
		path := filepath.Join("testdata", f.Name())
		name := strings.TrimSuffix(f.Name(), filepath.Ext(f.Name()))
		t.Run(name, func(t *testing.T) {
			runTestScript(t, path)
		})
	}
}

func runTestScript(t *testing.T, file string) {
	server := newTestServer()
	content, err := ioutil.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	go server.ServeCodec(NewCodec(serverConn), 0)
	readbuf := bufio.NewReader(clientConn)
	for _, line := range strings.Split(string(content), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case len(line) == 0 || strings.HasPrefix(line, "//"):
			// skip comments, blank lines
			continue
		case strings.HasPrefix(line, "--> "):
			t.Log(line)
			// write to connection
			clientConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := io.WriteString(clientConn, line[4:]+"\n"); err != nil {
				t.Fatalf("write error: %v", err)
			}
		case strings.HasPrefix(line, "<-- "):
			t.Log(line)
			want := line[4:]
			// read line from connection and compare text
			clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
			sent, err := readbuf.ReadString('\n')
			if err != nil {
				t.Fatalf("read error: %v", err)
			}
			sent = strings.TrimRight(sent, "\r\n")
			if sent != want {
				t.Errorf("wrong line from server\ngot:  %s\nwant: %s", sent, want)
			}
		default:
			panic("invalid line in test script: " + line)
		}
	}
}

// This test checks that responses are delivered for very short-lived connections that
// only carry a single request.
func TestServerShortLivedConn(t *testing.T) {
	server := newTestServer()
	defer server.Stop()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal("can't listen:", err)
	}
	defer listener.Close()
	go server.ServeListener(listener)

	var (
		request  = `{"jsonrpc":"2.0","id":1,"method":"rpc_modules"}` + "\n"
		wantResp = `{"jsonrpc":"2.0","id":1,"result":{"nftest":"1.0","rpc":"1.0","test":"1.0"}}` + "\n"
		deadline = time.Now().Add(10 * time.Second)
	)
	for i := 0; i < 20; i++ {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal("can't dial:", err)
		}
		defer conn.Close()
		conn.SetDeadline(deadline)
		// Write the request, then half-close the connection so the server stops reading.
		conn.Write([]byte(request))
		conn.(*net.TCPConn).CloseWrite()
		// Now try to get the response.
		buf := make([]byte, 2000)
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatal("read error:", err)
		}
		if !bytes.Equal(buf[:n], []byte(wantResp)) {
			t.Fatalf("wrong response: %s", buf[:n])
		}
	}
}

func TestServerBatchLimit(t *testing.T) {
	server := newTestServer()
	defer server.Stop()

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	go server.ServeCodec(NewCodec(serverConn), 0)

	var batch strings.Builder
	batch.WriteByte('[')
	for i := 0; i <= defaultBatchRequestLimit; i++ {
		if i > 0 {
			batch.WriteByte(',')
		}
		batch.WriteString(`{"jsonrpc":"2.0","id":1,"method":"test_noArgsRets"}`)
	}
	batch.WriteString("]\n")

	clientConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(clientConn, batch.String()); err != nil {
		t.Fatalf("write error: %v", err)
	}

	readbuf := bufio.NewReader(clientConn)
	clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	sent, err := readbuf.ReadString('\n')
	if err != nil {
		t.Fatalf("read error: %v", err)
	}
	sent = strings.TrimRight(sent, "\r\n")
	want := `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"batch too large"}}`
	if sent != want {
		t.Fatalf("wrong response from server\ngot:  %s\nwant: %s", sent, want)
	}
}

func TestServerBatchResponseMaxSize(t *testing.T) {
	server := NewServer()
	defer server.Stop()
	// Each response is ~10MB, so 3 responses exceed 25MB defaultBatchResponseMaxSize
	server.RegisterName("test", largeRespService{10 * 1024 * 1024})

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	go server.ServeCodec(NewCodec(serverConn), 0)

	batch := `[` +
		`{"jsonrpc":"2.0","id":1,"method":"test_largeResp"},` +
		`{"jsonrpc":"2.0","id":2,"method":"test_largeResp"},` +
		`{"jsonrpc":"2.0","id":3,"method":"test_largeResp"},` +
		`{"jsonrpc":"2.0","id":4,"method":"test_largeResp"}` +
		`]` + "\n"

	clientConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.WriteString(clientConn, batch); err != nil {
		t.Fatalf("write error: %v", err)
	}

	readbuf := bufio.NewReader(clientConn)
	clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
	sent, err := readbuf.ReadString('\n')
	if err != nil {
		t.Fatalf("read error: %v", err)
	}
	if !strings.Contains(sent, "batch response too large") {
		t.Fatalf("expected 'batch response too large' error in response, got len=%d", len(sent))
	}
}

func TestServerAllowedMethods(t *testing.T) {
	server := newTestServer()
	defer server.Stop()
	server.SetAllowedMethods([]string{"test_noArgsRets", " test_echo "})

	clientConn, serverConn := net.Pipe()
	defer clientConn.Close()
	go server.ServeCodec(NewCodec(serverConn), 0)

	readbuf := bufio.NewReader(clientConn)
	send := func(req string) string {
		t.Helper()
		clientConn.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(clientConn, req+"\n"); err != nil {
			t.Fatalf("write error: %v", err)
		}
		clientConn.SetReadDeadline(time.Now().Add(5 * time.Second))
		resp, err := readbuf.ReadString('\n')
		if err != nil {
			t.Fatalf("read error: %v", err)
		}
		return strings.TrimRight(resp, "\r\n")
	}

	// Allowed method succeeds.
	if resp := send(`{"jsonrpc":"2.0","id":1,"method":"test_noArgsRets"}`); strings.Contains(resp, `"error"`) {
		t.Fatalf("expected allowed method to succeed, got %s", resp)
	}

	// Disallowed method returns -32601 method not found.
	if resp := send(`{"jsonrpc":"2.0","id":2,"method":"test_callMeBack"}`); !strings.Contains(resp, `-32601`) {
		t.Fatalf("expected disallowed method to return -32601, got %s", resp)
	}

	// Disallowed subscription returns -32601.
	if resp := send(`{"jsonrpc":"2.0","id":3,"method":"nftest_subscribe","params":["someSubscription",1,2]}`); !strings.Contains(resp, `-32601`) {
		t.Fatalf("expected disallowed subscription to return -32601, got %s", resp)
	}

	// Batch containing one allowed and one disallowed method enforces per-call filtering.
	batchResp := send(`[{"jsonrpc":"2.0","id":4,"method":"test_noArgsRets"},{"jsonrpc":"2.0","id":5,"method":"test_callMeBack"}]`)
	if !strings.Contains(batchResp, `"id":4,"result":null`) {
		t.Fatalf("expected allowed call in batch to succeed, got %s", batchResp)
	}
	if !strings.Contains(batchResp, `"id":5,"error":{"code":-32601`) {
		t.Fatalf("expected disallowed call in batch to fail with -32601, got %s", batchResp)
	}

	// Allowing *_subscribe automatically permits matching *_unsubscribe.
	server.SetAllowedMethods([]string{"nftest_subscribe"})
	subResp := send(`{"jsonrpc":"2.0","id":6,"method":"nftest_subscribe","params":["someSubscription",0,2]}`)
	if strings.Contains(subResp, `"error"`) {
		t.Fatalf("expected allowed subscribe to succeed, got %s", subResp)
	}
	unsubResp := send(`{"jsonrpc":"2.0","id":7,"method":"nftest_unsubscribe","params":["0x1"]}`)
	if !strings.Contains(unsubResp, `"id":7`) || strings.Contains(unsubResp, `-32601`) {
		t.Fatalf("expected matching unsubscribe to be auto-allowed, got %s", unsubResp)
	}
}


