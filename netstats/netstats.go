// Copyright 2016 The go-ethereum Authors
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

// Package netstats implements the network stats reporting service.
package netstats

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opencensus.io/trace"

	"github.com/gochain/gochain/v5/common"
	"github.com/gochain/gochain/v5/common/mclock"
	"github.com/gochain/gochain/v5/consensus"
	"github.com/gochain/gochain/v5/core"
	"github.com/gochain/gochain/v5/core/types"
	"github.com/gochain/gochain/v5/eth"
	"github.com/gochain/gochain/v5/log"
	"github.com/gochain/gochain/v5/p2p"
	"github.com/gochain/gochain/v5/rpc"
	"golang.org/x/net/websocket"
)

const (
	// historyUpdateRange is the number of blocks a node should report upon login or
	// history request.
	historyUpdateRange = 50

	// fullReportInterval controls how often periodic latency/pending/stats reports
	// are pushed. New blocks are still reported immediately via headCh.
	fullReportInterval = 15 * time.Second
)

type txPool interface {
	SubscribeNewTxsEvent(chan<- core.NewTxsEvent, string)
	UnsubscribeNewTxsEvent(chan<- core.NewTxsEvent)
}

type blockChain interface {
	SubscribeChainHeadEvent(chan<- core.ChainHeadEvent, string)
	UnsubscribeChainHeadEvent(chan<- core.ChainHeadEvent)
}

// Service implements a GoChain netstats reporting daemon that pushes local
// chain statistics up to a monitoring server. When multiple comma-separated
// node names are configured, a dedicated reporter connection is maintained for
// each name.
type Service struct {
	server *p2p.Server      // Peer-to-peer server to retrieve networking infos
	eth    *eth.GoChain     // Full GoChain service if monitoring a full node
	engine consensus.Engine // Consensus engine to retrieve variadic block fields

	nodes []string // Names of the nodes to display on the monitoring page
	pass  string   // Password to authorize access to the monitoring page
	host  string   // Remote address of the monitoring service

	stopOnce sync.Once
	stopCh   chan struct{}
	wg       sync.WaitGroup
}

// reporter manages a single netstats WebSocket session for one reported node name.
type reporter struct {
	service *Service
	node    string

	headCh chan *types.Block
	txCh   chan struct{}
	pongCh chan struct{}
	histCh chan []uint64

	lastReportedBlock common.Hash
}

type Config struct {
	Name   string `toml:",omitempty"`
	Secret string `toml:",omitempty"`
	URL    string `toml:",omitempty"`
}

// parseNodeNames splits a comma-separated netstats name list into unique,
// trimmed node names while preserving order. An empty input preserves the
// legacy unnamed-node form ([]string{""}).
func parseNodeNames(raw string) []string {
	if raw == "" {
		return []string{""}
	}
	seen := make(map[string]struct{})
	var names []string
	for _, part := range strings.Split(raw, ",") {
		name := strings.TrimSpace(part)
		if name == "" {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names
}

// ParseConfig parses the netstats flag. It has the form "nodename[,nodename2,...]:secret@host:port".
func ParseConfig(flag string) (Config, error) {
	re := regexp.MustCompile("([^:@]*)(:([^@]*))?@(.+)")
	parts := re.FindStringSubmatch(flag)
	if len(parts) != 5 {
		return Config{}, fmt.Errorf("invalid netstats flag: \"%s\", should be nodename[,nodename2,...]:secret@host:port", flag)
	}
	if parts[1] != "" && len(parseNodeNames(parts[1])) == 0 {
		return Config{}, fmt.Errorf("invalid netstats flag: \"%s\" contains no valid node names", flag)
	}
	return Config{
		Name:   parts[1],
		Secret: parts[3],
		URL:    parts[4],
	}, nil
}

// New returns a monitoring service ready for stats reporting.
func New(cfg Config, ethServ *eth.GoChain) *Service {
	// Assemble and return the stats service
	var engine consensus.Engine
	if ethServ != nil {
		engine = ethServ.Engine()
	}
	nodes := parseNodeNames(cfg.Name)
	if len(nodes) == 0 {
		nodes = []string{""}
	}
	return &Service{
		eth:    ethServ,
		engine: engine,
		nodes:  nodes,
		pass:   cfg.Secret,
		host:   cfg.URL,
		stopCh: make(chan struct{}),
	}
}

func (s *Service) newReporter(name string) *reporter {
	return &reporter{
		service: s,
		node:    name,
		headCh:  make(chan *types.Block, 1),
		txCh:    make(chan struct{}, 1),
		pongCh:  make(chan struct{}, 1),
		histCh:  make(chan []uint64, 1),
	}
}

// Protocols implements node.Service, returning the P2P network protocols used
// by the stats service (nil as it doesn't use the devp2p overlay network).
func (s *Service) Protocols() []p2p.Protocol { return nil }

// APIs implements node.Service, returning the RPC API endpoints provided by the
// stats service (nil as it doesn't provide any user callable APIs).
func (s *Service) APIs() []rpc.API { return nil }

// Start implements node.Service, starting up the monitoring and reporting daemon.
func (s *Service) Start(server *p2p.Server) error {
	s.server = server

	reporters := make([]*reporter, len(s.nodes))
	for i, name := range s.nodes {
		reporters[i] = s.newReporter(name)
	}

	quitCh := s.fanOutEvents(reporters)
	urls := s.resolveURLs()
	for _, r := range reporters {
		s.wg.Add(1)
		go func(r *reporter) {
			defer s.wg.Done()
			r.loop(urls, quitCh)
		}(r)
	}

	log.Info("Stats daemon started", "nodes", s.nodes)
	return nil
}

// Stop implements node.Service, terminating the monitoring and reporting daemon.
func (s *Service) Stop() error {
	s.stopOnce.Do(func() {
		close(s.stopCh)
	})
	s.wg.Wait()
	log.Info("Stats daemon stopped")
	return nil
}

func (s *Service) resolveURLs() []string {
	// Resolve the URL, defaulting to TLS, but falling back to none too
	path := fmt.Sprintf("%s/api", s.host)
	if !strings.Contains(path, "://") { // url.Parse and url.IsAbs is unsuitable (https://github.com/golang/go/issues/19779)
		return []string{"wss://" + path, "ws://" + path}
	}
	return []string{path}
}

// fanOutEvents subscribes once to blockchain head and txpool events and fans
// them out non-blockingly to each reporter. The returned channel is closed when
// the service stops or either subscription terminates.
func (s *Service) fanOutEvents(reporters []*reporter) <-chan struct{} {
	var blockchain blockChain = s.eth.BlockChain()
	var txpool txPool = s.eth.TxPool()

	chainHeadCh := make(chan core.ChainHeadEvent, 1)
	txEventCh := make(chan core.NewTxsEvent, 1)
	quitCh := make(chan struct{})

	blockchain.SubscribeChainHeadEvent(chainHeadCh, "netstats.Service")
	txpool.SubscribeNewTxsEvent(txEventCh, "netstats.Service")
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer close(quitCh)
		defer blockchain.UnsubscribeChainHeadEvent(chainHeadCh)
		defer txpool.UnsubscribeNewTxsEvent(txEventCh)

		var lastTx mclock.AbsTime
		for {
			select {
			case <-s.stopCh:
				return

			// Notify of chain head events.
			case head, ok := <-chainHeadCh:
				if !ok {
					return
				}
				for _, r := range reporters {
					select {
					case r.headCh <- head.Block:
					default:
					}
				}

			// Notify of new transaction events, but drop if too frequent
			case _, ok := <-txEventCh:
				if !ok {
					return
				}
				if time.Duration(mclock.Now()-lastTx) < time.Second {
					continue
				}
				lastTx = mclock.Now()

				for _, r := range reporters {
					select {
					case r.txCh <- struct{}{}:
					default:
					}
				}
			}
		}
	}()
	return quitCh
}

// loop keeps trying to connect to the netstats server for this reporter name,
// reporting chain events until termination.
func (r *reporter) loop(urls []string, quitCh <-chan struct{}) {
	// Loop reporting until termination
	for {
		select {
		case <-quitCh:
			return
		default:
		}
		conn := r.connect(urls)
		if conn == nil {
			select {
			case <-quitCh:
				return
			case <-time.After(10 * time.Second):
			}
			continue
		}
		select {
		case <-quitCh:
			conn.Close()
			return
		default:
		}
		// Respond to specific requests.
		r.service.wg.Add(1)
		go func(conn *websocket.Conn) {
			defer r.service.wg.Done()
			r.readLoop(conn)
		}(conn)
		// Scheduled and triggered reports.
		r.reportLoop(conn, quitCh)
		select {
		case <-quitCh:
			return
		default:
		}
	}
}

// connect establishes a websocket connection to the server on any supported URL, or returns nil if unable.
func (r *reporter) connect(urls []string) *websocket.Conn {
	var (
		conf *websocket.Config
		conn *websocket.Conn
		err  error
	)
	for _, url := range urls {
		if conf, err = websocket.NewConfig(url, "http://localhost/"); err != nil {
			continue
		}
		conf.Dialer = &net.Dialer{Timeout: 5 * time.Second}
		if conn, err = websocket.DialConfig(conf); err == nil {
			break
		}
	}
	if err != nil {
		log.Warn("Stats server unreachable", "node", r.node, "err", err)
		return nil
	}
	// Authenticate the client with the server
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err = r.login(conn); err != nil {
		log.Warn("Stats login failed", "node", r.node, "err", err)
		conn.Close()
		return nil
	}
	_ = conn.SetDeadline(time.Time{})
	return conn
}

// readLoop loops as long as the connection is alive and retrieves data packets
// from the network socket. If any of them match an active request, it forwards
// it, if they themselves are requests it initiates a reply, and lastly it drops
// unknown packets.
func (r *reporter) readLoop(conn *websocket.Conn) {
	// If the read loop exits, close the connection
	defer conn.Close()

	for {
		// Retrieve the next generic network packet and bail out on error
		var msg map[string][]interface{}
		if err := websocket.JSON.Receive(conn, &msg); err != nil {
			log.Warn("Failed to decode stats server message", "node", r.node, "err", err)
			return
		}
		log.Trace("Received message from stats server", "node", r.node, "msg", msg)
		if len(msg["emit"]) == 0 {
			log.Warn("Stats server sent non-broadcast", "node", r.node, "msg", msg)
			return
		}
		command, ok := msg["emit"][0].(string)
		if !ok {
			log.Warn("Invalid stats server message type", "node", r.node, "type", msg["emit"][0])
			return
		}
		// If the message is a ping reply, deliver (someone must be listening!)
		if len(msg["emit"]) == 2 && command == "node-pong" {
			select {
			case r.pongCh <- struct{}{}:
				// Pong delivered, continue listening
				continue
			default:
				// Ping routine dead, abort
				log.Warn("Stats server pinger seems to have died", "node", r.node)
				return
			}
		}
		// If the message is a history request, forward to the event processor
		if len(msg["emit"]) == 2 && command == "history" {
			// Make sure the request is valid and doesn't crash us
			request, ok := msg["emit"][1].(map[string]interface{})
			if !ok {
				log.Warn("Invalid stats history request", "node", r.node, "msg", msg["emit"][1])
				select {
				case r.histCh <- nil:
				default:
				}
				continue // Netstats sometime sends invalid history requests, ignore those
			}
			list, ok := request["list"].([]interface{})
			if !ok {
				log.Warn("Invalid stats history block list", "node", r.node, "list", request["list"])
				return
			}
			// Convert the block number list to an integer list
			numbers := make([]uint64, len(list))
			for i, num := range list {
				n, ok := num.(float64)
				if !ok {
					log.Warn("Invalid stats history block number", "node", r.node, "number", num)
					return
				}
				numbers[i] = uint64(n)
			}
			select {
			case r.histCh <- numbers:
				continue
			default:
			}
		}
		// Report anything else and continue
		log.Info("Unknown stats message", "node", r.node, "msg", msg)
	}
}

// reportLoop sends status updates until the connection breaks.
func (r *reporter) reportLoop(conn *websocket.Conn, quitCh <-chan struct{}) {
	defer conn.Close()
	r.lastReportedBlock = common.Hash{}

	// Send the initial stats so our node looks decent from the get go
	if err := r.report(context.Background(), conn, quitCh, true); err != nil {
		log.Warn("Initial stats report failed", "node", r.node, "err", err)
		return
	}

	fullReport := time.NewTicker(fullReportInterval)
	defer fullReport.Stop()

	var err error
	for err == nil {
		select {
		case <-quitCh:
			return

		case <-fullReport.C:
			ctx, span := trace.StartSpan(context.Background(), "Service.reportLoop-fullReport")
			if err = r.report(ctx, conn, quitCh, false); err != nil {
				log.Warn("Full stats report failed", "node", r.node, "err", err)
			}
			span.End()
		case list := <-r.histCh:
			ctx, span := trace.StartSpan(context.Background(), "Service.reportLoop-histCh")
			if err = r.reportHistory(ctx, conn, list); err != nil {
				log.Warn("Requested history report failed", "node", r.node, "err", err)
			}
			span.End()
		case head := <-r.headCh:
			ctx, span := trace.StartSpan(context.Background(), "Service.reportLoop-headCh")
			if err = r.reportBlock(ctx, conn, head); err != nil {
				log.Warn("Block stats report failed", "node", r.node, "err", err)
			}
			if err == nil {
				if err = r.reportPending(ctx, conn); err != nil {
					log.Warn("Post-block transaction stats report failed", "node", r.node, "err", err)
				}
			}
			span.End()
		case <-r.txCh:
			ctx, span := trace.StartSpan(context.Background(), "Service.reportLoop-txCh")
			if err = r.reportPending(ctx, conn); err != nil {
				log.Warn("Transaction stats report failed", "node", r.node, "err", err)
			}
			span.End()
		}
	}
}

// nodeInfo is the collection of metainformation about a node that is displayed
// on the monitoring page.
type nodeInfo struct {
	Name     string `json:"name"`
	Node     string `json:"node"`
	Port     int    `json:"port"`
	Network  string `json:"net"`
	Protocol string `json:"protocol"`
	API      string `json:"api"`
	Os       string `json:"os"`
	OsVer    string `json:"os_v"`
	Client   string `json:"client"`
	History  bool   `json:"canUpdateHistory"`
}

// authMsg is the authentication infos needed to login to a monitoring server.
type authMsg struct {
	Id     string   `json:"id"`
	Info   nodeInfo `json:"info"`
	Secret string   `json:"secret"`
}

// login tries to authorize the client at the remote server.
func (r *reporter) login(conn *websocket.Conn) error {
	// Construct and send the login authentication
	infos := r.service.server.NodeInfo()

	var network, protocol string
	if info := infos.Protocols["eth"]; info != nil {
		network = fmt.Sprintf("%d", info.(*eth.NodeInfo).Network)
		protocol = fmt.Sprintf("eth/%d", eth.ProtocolVersions[0])
	}
	auth := &authMsg{
		Id: r.node,
		Info: nodeInfo{
			Name:     r.node,
			Node:     infos.Name,
			Port:     infos.Ports.Listener,
			Network:  network,
			Protocol: protocol,
			API:      "No",
			Os:       runtime.GOOS,
			OsVer:    runtime.GOARCH,
			Client:   "0.1.1",
			History:  true,
		},
		Secret: r.service.pass,
	}
	login := map[string][]interface{}{
		"emit": {"hello", auth},
	}
	if err := websocket.JSON.Send(conn, login); err != nil {
		return err
	}
	// Retrieve the remote ack or connection termination
	var ack map[string][]string
	if err := websocket.JSON.Receive(conn, &ack); err != nil || len(ack["emit"]) != 1 || ack["emit"][0] != "ready" {
		return errors.New("unauthorized")
	}
	return nil
}

// report collects all possible data to report and send it to the stats server.
// This should only be used on reconnects or rarely to avoid overloading the
// server. Use the individual methods for reporting subscribed events.
func (r *reporter) report(ctx context.Context, conn *websocket.Conn, quitCh <-chan struct{}, forceBlock bool) error {
	ctx, span := trace.StartSpan(ctx, "Service.report")
	defer span.End()

	if err := r.reportLatency(ctx, conn, quitCh); err != nil {
		return err
	}
	if forceBlock || r.shouldReportHead() {
		if err := r.reportBlock(ctx, conn, nil); err != nil {
			return err
		}
	}
	if err := r.reportPending(ctx, conn); err != nil {
		return err
	}
	if err := r.reportStats(ctx, conn); err != nil {
		return err
	}
	return nil
}

func (r *reporter) shouldReportHead() bool {
	header := r.service.eth.BlockChain().CurrentHeader()
	if header == nil {
		return true
	}
	return shouldReportBlock(r.lastReportedBlock, header.Hash())
}

func shouldReportBlock(lastReported, current common.Hash) bool {
	return lastReported == (common.Hash{}) || lastReported != current
}

// reportLatency sends a ping request to the server, measures the RTT time and
// finally sends a latency update.
func (r *reporter) reportLatency(ctx context.Context, conn *websocket.Conn, quitCh <-chan struct{}) error {
	ctx, span := trace.StartSpan(ctx, "Service.reportLatency")
	defer span.End()

	// Drain any stale pong before issuing a new ping.
	select {
	case <-r.pongCh:
	default:
	}

	// Send the current time to the netstats server
	start := time.Now()

	ping := map[string][]interface{}{
		"emit": {"node-ping", map[string]string{
			"id":         r.node,
			"clientTime": start.String(),
		}},
	}
	if err := websocket.JSON.Send(conn, ping); err != nil {
		return err
	}
	// Wait for the pong request to arrive back
	select {
	case <-r.pongCh:
		// Pong delivered, report the latency
	case <-quitCh:
		return errors.New("stats service stopped")
	case <-time.After(5 * time.Second):
		// Ping timeout, abort
		return errors.New("ping timed out")
	}
	latency := strconv.Itoa(int((time.Since(start) / time.Duration(2)).Nanoseconds() / 1000000))

	// Send back the measured latency
	log.Trace("Sending measured latency to netstats", "node", r.node, "latency", latency)

	stats := map[string][]interface{}{
		"emit": {"latency", map[string]string{
			"id":      r.node,
			"latency": latency,
		}},
	}
	return websocket.JSON.Send(conn, stats)
}

// blockStats is the information to report about individual blocks.
type blockStats struct {
	Number     *big.Int       `json:"number"`
	Hash       common.Hash    `json:"hash"`
	ParentHash common.Hash    `json:"parentHash"`
	Timestamp  *big.Int       `json:"timestamp"`
	Miner      common.Address `json:"miner"`
	GasUsed    uint64         `json:"gasUsed"`
	GasLimit   uint64         `json:"gasLimit"`
	Diff       string         `json:"difficulty"`
	TotalDiff  string         `json:"totalDifficulty"`
	Txs        []txStats      `json:"transactions"`
	TxCount    uint64         `json:"transactionCount"`
	TxHash     common.Hash    `json:"transactionsRoot"`
	Root       common.Hash    `json:"stateRoot"`
	Uncles     uncleStats     `json:"uncles"`
}

// txStats is the information to report about individual transactions.
type txStats struct {
	Hash common.Hash `json:"hash"`
}

// uncleStats is a custom wrapper around an uncle array to force serializing
// empty arrays instead of returning null for them.
type uncleStats []*types.Header

func (s uncleStats) MarshalJSON() ([]byte, error) {
	if uncles := ([]*types.Header)(s); len(uncles) > 0 {
		return json.Marshal(uncles)
	}
	return []byte("[]"), nil
}

// reportBlock retrieves the current chain head and reports it to the stats server.
func (r *reporter) reportBlock(ctx context.Context, conn *websocket.Conn, block *types.Block) error {
	ctx, span := trace.StartSpan(ctx, "Service.reportBlock")
	defer span.End()

	// Gather the block details from the header or block chain
	details := r.service.assembleBlockStats(ctx, block)

	// Assemble the block report and send it to the server
	log.Trace("Sending new block to netstats", "node", r.node, "number", details.Number, "hash", details.Hash)

	stats := map[string]interface{}{
		"id":    r.node,
		"block": details,
	}
	report := map[string][]interface{}{
		"emit": {"block", stats},
	}
	if err := websocket.JSON.Send(conn, report); err != nil {
		return err
	}
	r.lastReportedBlock = details.Hash
	return nil
}

// assembleBlockStats retrieves any required metadata to report a single block
// and assembles the block stats. If block is nil, the current head is processed.
func (s *Service) assembleBlockStats(ctx context.Context, block *types.Block) *blockStats {
	ctx, span := trace.StartSpan(ctx, "Service.assembleBlockStats")
	defer span.End()

	// Gather the block infos from the local blockchain
	if block == nil {
		block = s.eth.BlockChain().CurrentBlock()
	}
	header := block.Header()
	td := s.eth.BlockChain().GetTd(header.Hash(), header.Number.Uint64())

	txCount := len(block.Transactions())
	txs := make([]txStats, txCount)
	for i, tx := range block.Transactions() {
		txs[i].Hash = tx.Hash()
	}
	uncles := block.Uncles()

	// Assemble and return the block stats
	author, _ := s.engine.Author(header)

	return &blockStats{
		Number:     header.Number,
		Hash:       header.Hash(),
		ParentHash: header.ParentHash,
		Timestamp:  header.Time,
		Miner:      author,
		GasUsed:    header.GasUsed,
		GasLimit:   header.GasLimit,
		Diff:       header.Difficulty.String(),
		TotalDiff:  td.String(),
		TxCount:    uint64(txCount),
		Txs:        txs,
		TxHash:     header.TxHash,
		Root:       header.Root,
		Uncles:     uncles,
	}
}

// reportHistory retrieves the most recent batch of blocks and reports it to the
// stats server.
func (r *reporter) reportHistory(ctx context.Context, conn *websocket.Conn, list []uint64) error {
	ctx, span := trace.StartSpan(ctx, "Service.reportHistory")
	defer span.End()

	// Figure out the indexes that need reporting
	indexes := make([]uint64, 0, historyUpdateRange)
	if len(list) > 0 {
		// Specific indexes requested, send them back in particular
		indexes = append(indexes, list...)
	} else {
		// No indexes requested, send back the top ones
		head := r.service.eth.BlockChain().CurrentHeader().Number.Int64()
		start := head - historyUpdateRange + 1
		if start < 0 {
			start = 0
		}
		for i := uint64(start); i <= uint64(head); i++ {
			indexes = append(indexes, i)
		}
	}
	// Gather the batch of blocks to report
	history := make([]*blockStats, len(indexes))
	for i, number := range indexes {
		// Retrieve the next block if it's known to us
		block := r.service.eth.BlockChain().GetBlockByNumber(number)
		// If we do have the block, add to the history and continue
		if block != nil {
			history[len(history)-1-i] = r.service.assembleBlockStats(ctx, block)
			continue
		}
		// Ran out of blocks, cut the report short and send
		history = history[len(history)-i:]
		break
	}
	// Assemble the history report and send it to the server
	if len(history) > 0 {
		log.Trace("Sending historical blocks to netstats", "node", r.node, "first", history[0].Number, "last", history[len(history)-1].Number)
	} else {
		log.Trace("No history to send to stats server", "node", r.node)
	}
	stats := map[string]interface{}{
		"id":      r.node,
		"history": history,
	}
	report := map[string][]interface{}{
		"emit": {"history", stats},
	}
	return websocket.JSON.Send(conn, report)
}

// pendStats is the information to report about pending transactions.
type pendStats struct {
	Pending int `json:"pending"`
}

// reportPending retrieves the current number of pending transactions and reports
// it to the stats server.
func (r *reporter) reportPending(ctx context.Context, conn *websocket.Conn) error {
	ctx, span := trace.StartSpan(ctx, "Service.reportPending")
	defer span.End()

	// Retrieve the pending count from the local blockchain
	pending, _ := r.service.eth.TxPool().Stats()
	// Assemble the transaction stats and send it to the server
	log.Trace("Sending pending transactions to netstats", "node", r.node, "count", pending)

	stats := map[string]interface{}{
		"id": r.node,
		"stats": &pendStats{
			Pending: pending,
		},
	}
	report := map[string][]interface{}{
		"emit": {"pending", stats},
	}
	return websocket.JSON.Send(conn, report)
}

// nodeStats is the information to report about the local node.
type nodeStats struct {
	Active   bool `json:"active"`
	Syncing  bool `json:"syncing"`
	Mining   bool `json:"mining"`
	Hashrate int  `json:"hashrate"`
	Peers    int  `json:"peers"`
	GasPrice int  `json:"gasPrice"`
	Uptime   int  `json:"uptime"`
}

// reportStats retrieves various stats about the node at the networking and
// mining layer and reports it to the stats server.
func (r *reporter) reportStats(ctx context.Context, conn *websocket.Conn) error {
	ctx, span := trace.StartSpan(ctx, "Service.reportStats")
	defer span.End()

	// Gather the syncing and mining infos from the local miner instance
	mining := r.service.eth.Miner().Mining()

	sync := r.service.eth.Downloader().Progress()
	syncing := isSyncing(r.service.eth.BlockChain().CurrentHeader().Number.Uint64(), sync.HighestBlock)

	var gasprice int
	if price, err := r.service.eth.ApiBackend.SuggestPrice(ctx); err == nil && price != nil {
		gasprice = int(price.Uint64())
	}
	// Assemble the node stats and send it to the server
	log.Trace("Sending node details to netstats", "node", r.node)

	stats := map[string]interface{}{
		"id": r.node,
		"stats": &nodeStats{
			Active:   true,
			Mining:   mining,
			Peers:    r.service.server.PeerCount(),
			GasPrice: gasprice,
			Syncing:  syncing,
			Uptime:   100,
		},
	}
	report := map[string][]interface{}{
		"emit": {"stats", stats},
	}
	return websocket.JSON.Send(conn, report)
}

func isSyncing(current, highest uint64) bool {
	return current < highest
}
