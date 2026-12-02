package clique

import (
	"bytes"
	"context"
	"math/big"
	"sort"
	"testing"

	"github.com/gochain/gochain/v5/accounts"
	"github.com/gochain/gochain/v5/common"
	"github.com/gochain/gochain/v5/consensus"
	"github.com/gochain/gochain/v5/core"
	"github.com/gochain/gochain/v5/core/state"
	"github.com/gochain/gochain/v5/core/types"
	"github.com/gochain/gochain/v5/crypto"
	"github.com/gochain/gochain/v5/ethdb"
	"github.com/gochain/gochain/v5/params"
)

func TestExtraData(t *testing.T) {
	for _, test := range []extraDataTest{
		{
			name:          "normal-voter-vote",
			data:          []byte("vanity string!\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01#Eg\x89\xff"),
			vanity:        "vanity string!",
			candidate:     common.HexToAddress("0x123456789"),
			voterElection: true,
		},
		{
			name:          "normal-signer-vote",
			data:          []byte("test\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x01#Eg\x89\x00"),
			vanity:        "test",
			candidate:     common.HexToAddress("0x123456789"),
			voterElection: false,
		},
		{
			name:   "spaces-no-vote",
			data:   []byte("  spaces   \x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00"),
			vanity: "  spaces   ",
		},
	} {
		t.Run(test.name, test.run)
	}
}

type extraDataTest struct {
	name          string
	data          []byte
	vanity        string
	candidate     common.Address
	voterElection bool
}

func (test *extraDataTest) run(t *testing.T) {
	if vanity := string(bytes.TrimRight(ExtraVanity(test.data), "\x00")); vanity != test.vanity {
		t.Errorf("expected vanity %q but got %q", test.vanity, vanity)
	}
	if ExtraHasVote(test.data) {
		if test.candidate == (common.Address{}) {
			t.Errorf("unexpected vote: %s voter election: %t", ExtraCandidate(test.data), ExtraIsVoterElection(test.data))
		} else {
			candidate, isVoter := ExtraCandidate(test.data), ExtraIsVoterElection(test.data)
			if candidate != test.candidate {
				t.Errorf("expected candidate %s but got %s", test.candidate.Hex(), candidate.Hex())
			}
			if isVoter != test.voterElection {
				t.Errorf("expected voterElections %t but got %t", test.voterElection, isVoter)
			}
		}
	} else {
		if test.candidate != (common.Address{}) {
			t.Errorf("expected vote but got none: %s voter election: %t", test.candidate.Hex(), test.voterElection)
		}
	}

	var extra []byte
	extra = append(extra, test.vanity...)
	extra = ExtraEnsureVanity(extra)
	if test.candidate != (common.Address{}) {
		extra = ExtraAppendVote(extra, test.candidate, test.voterElection)
	}
	if !bytes.Equal(test.data, extra) {
		t.Errorf("expected:\n\t%q\ngot:\n\t%q", test.data, extra)
	}
}

func TestCalcDifficulty(t *testing.T) {
	addrs := []common.Address{
		common.StringToAddress("0abcdefghijklmnopqrs"),
		common.StringToAddress("1abcdefghijklmnopqrs"),
		common.StringToAddress("2abcdefghijklmnopqrs"),
		common.StringToAddress("3abcdefghijklmnopqrs"),
		common.StringToAddress("4abcdefghijklmnopqrs"),
		common.StringToAddress("5abcdefghijklmnopqrs"),
	}
	for _, test := range []testCalcDifficulty{
		// Genesis.
		{
			name: "3/genesis",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 0,
				addrs[1]: 0,
				addrs[2]: 0,
			},
		},
		{
			name: "6/genesis",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 0,
				addrs[1]: 0,
				addrs[2]: 0,
				addrs[3]: 0,
				addrs[4]: 0,
				addrs[5]: 0,
			},
		},

		// All signed.
		{
			name: "3/all-signed/in-turn",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 1,
				addrs[1]: 2,
				addrs[2]: 3,
			},
		},
		{
			name: "3/all-signed/out-of-turn",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 1,
				addrs[1]: 4,
				addrs[2]: 3,
			},
		},
		{
			name: "6/all-signed/in-turn",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 1,
				addrs[1]: 2,
				addrs[2]: 3,
				addrs[3]: 4,
				addrs[4]: 5,
				addrs[5]: 6,
			},
		},
		{
			name: "6/all-signed/out-of-turn",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 9,
				addrs[1]: 2,
				addrs[2]: 7,
				addrs[3]: 8,
				addrs[4]: 5,
				addrs[5]: 6,
			},
		},

		// One new.
		{
			name: "3/one-new",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 0,
				addrs[1]: 4,
				addrs[2]: 3,
			},
		},
		{
			name: "6/one-new",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 1,
				addrs[1]: 2,
				addrs[2]: 3,
				addrs[3]: 4,
				addrs[4]: 5,
				addrs[5]: 0,
			},
		},

		// Multiple new.
		{
			name: "3/multiple-new",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 0,
				addrs[1]: 0,
				addrs[2]: 3,
			},
		},
		{
			name: "6/multiple-new",
			lastSigned: map[common.Address]uint64{
				addrs[0]: 0,
				addrs[1]: 0,
				addrs[2]: 3,
				addrs[3]: 0,
				addrs[4]: 0,
				addrs[5]: 0,
			},
		},
	} {
		t.Run(test.name, test.run)
	}
}

type testCalcDifficulty struct {
	name       string
	lastSigned map[common.Address]uint64
}

func (test *testCalcDifficulty) run(t *testing.T) {
	var signers []common.Address
	for addr := range test.lastSigned {
		signers = append(signers, addr)
	}
	sort.Slice(signers, func(i, j int) bool {
		iAddr, jAddr := signers[i], signers[j]
		iN, jN := test.lastSigned[iAddr], test.lastSigned[jAddr]
		if iN != jN {
			return iN < jN
		}
		return bytes.Compare(iAddr[:], jAddr[:]) < 0
	})
	for i, signer := range signers {
		exp := len(signers) - i
		if exp <= len(signers)/2 {
			exp = 0
		}
		got := CalcDifficulty(test.lastSigned, signer)
		if got != uint64(exp) {
			t.Errorf("expected difficulty %d but got %d", exp, got)
		}
	}
}

type mockAPIChainReader struct {
	headers []*types.Header
}

func (m *mockAPIChainReader) Config() *params.ChainConfig {
	return params.AllCliqueProtocolChanges
}
func (m *mockAPIChainReader) CurrentHeader() *types.Header {
	return m.headers[len(m.headers)-1]
}
func (m *mockAPIChainReader) GetHeader(hash common.Hash, number uint64) *types.Header {
	if int(number) < len(m.headers) && m.headers[number].Hash() == hash {
		return m.headers[number]
	}
	return nil
}
func (m *mockAPIChainReader) GetHeaderByNumber(number uint64) *types.Header {
	if int(number) < len(m.headers) {
		return m.headers[number]
	}
	return nil
}
func (m *mockAPIChainReader) GetHeaderByHash(hash common.Hash) *types.Header {
	for _, h := range m.headers {
		if h.Hash() == hash {
			return h
		}
	}
	return nil
}
func (m *mockAPIChainReader) GetBlock(hash common.Hash, number uint64) *types.Block {
	return nil
}

func TestAPI_GetVotersAtHashAndStatus(t *testing.T) {
	accounts := newTesterAccountPool()
	signerA := accounts.address("A")
	voterB := accounts.address("B")

	db := ethdb.NewMemDatabase()
	gspec := &core.Genesis{
		ExtraData: ExtraEnsureVanity(nil),
		Signers:   []common.Address{signerA},
		Voters:    []common.Address{signerA, voterB},
		Signer:    make([]byte, signatureLength),
	}
	genesis := gspec.MustCommit(db).Header()
	block1 := &types.Header{
		Number:     big.NewInt(1),
		ParentHash: genesis.Hash(),
		UncleHash:  types.EmptyUncleHash,
		Difficulty: big.NewInt(1),
		Time:       big.NewInt(1),
		Extra:      ExtraEnsureVanity(nil),
	}
	accounts.sign(block1, "A")

	engine := New(params.AllCliqueProtocolChanges.Clique, db)
	chain := &mockAPIChainReader{headers: []*types.Header{genesis, block1}}
	api := &API{chain: chain, clique: engine}

	voters, err := api.GetVotersAtHash(context.Background(), block1.Hash())
	if err != nil {
		t.Fatalf("GetVotersAtHash failed: %v", err)
	}
	if len(voters) != 2 {
		t.Fatalf("expected 2 voters, got %d", len(voters))
	}

	status, err := api.Status(context.Background())
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if status.NumBlocks != 1 {
		t.Fatalf("expected NumBlocks=1, got %d", status.NumBlocks)
	}
	if status.SigningStatus[signerA] != 1 {
		t.Fatalf("expected signerA activity=1, got %d", status.SigningStatus[signerA])
	}
	if status.InturnPercent != 100 {
		t.Fatalf("expected InturnPercent=100, got %v", status.InturnPercent)
	}
	if len(status.Signers) != 1 {
		t.Fatalf("expected 1 signer, got %d", len(status.Signers))
	}
	if len(status.Stakers) != 2 {
		t.Fatalf("expected 2 stakers, got %d", len(status.Stakers))
	}
}

func (ap *testerAccountPool) signFn(name string) consensus.SignerFn {
	_ = ap.address(name)
	key := ap.accounts[name]
	return func(account accounts.Account, mimeType string, data []byte) ([]byte, error) {
		return crypto.Sign(crypto.Keccak256(data), key)
	}
}

func TestMultiSignerRotation(t *testing.T) {
	pool := newTesterAccountPool()
	signerA := pool.address("A")
	signerB := pool.address("B")
	signerC := pool.address("C")

	db := ethdb.NewMemDatabase()
	gspec := &core.Genesis{
		Config:    params.AllCliqueProtocolChanges,
		Timestamp: 1,
		ExtraData: ExtraEnsureVanity(nil),
		Signers:   []common.Address{signerA, signerB, signerC},
		Voters:    []common.Address{signerA, signerB, signerC},
		Signer:    make([]byte, signatureLength),
	}
	genesis := gspec.MustCommit(db)

	engine := New(&params.CliqueConfig{Period: 1, Epoch: 30000}, db)
	engine.AuthorizeMulti(map[common.Address]consensus.SignerFn{
		signerA: pool.signFn("A"),
		signerB: pool.signFn("B"),
		signerC: pool.signFn("C"),
	})

	chain := &mockAPIChainReader{headers: []*types.Header{genesis.Header()}}
	stateDB, err := state.New(genesis.Root(), state.NewDatabase(db))
	if err != nil {
		t.Fatalf("failed to create state db: %v", err)
	}

	counts := make(map[common.Address]int)
	var prevSigner common.Address
	for blockNum := uint64(1); blockNum <= 6; blockNum++ {
		parent := chain.headers[blockNum-1]
		header := &types.Header{
			Number:     big.NewInt(int64(blockNum)),
			ParentHash: parent.Hash(),
			GasLimit:   parent.GasLimit,
			Coinbase:   signerA, // Deliberately fixed to verify Prepare updates Coinbase to active signer
		}
		if err := engine.Prepare(chain, header); err != nil {
			t.Fatalf("block %d: Prepare failed: %v", blockNum, err)
		}
		// Keep timestamps in the past so VerifyHeader does not reject as ErrFutureBlock.
		header.Time = big.NewInt(int64(blockNum + 1))

		if header.Difficulty.Uint64() != 3 {
			t.Fatalf("block %d: expected in-turn difficulty 3, got %d", blockNum, header.Difficulty.Uint64())
		}
		if header.Coinbase == prevSigner {
			t.Fatalf("block %d: signer %s signed consecutive blocks", blockNum, header.Coinbase.Hex())
		}

		block := engine.Finalize(chain, header, stateDB, nil, nil, true)
		sealed, _, err := engine.Seal(chain, block, make(chan struct{}))
		if err != nil {
			t.Fatalf("block %d: Seal failed: %v", blockNum, err)
		}
		if err := engine.VerifyHeader(chain, sealed.Header()); err != nil {
			t.Fatalf("block %d: VerifyHeader failed: %v", blockNum, err)
		}
		author, err := engine.Author(sealed.Header())
		if err != nil {
			t.Fatalf("block %d: Author failed: %v", blockNum, err)
		}
		if author != sealed.Coinbase() {
			t.Fatalf("block %d: recovered author %s != coinbase %s", blockNum, author.Hex(), sealed.Coinbase().Hex())
		}
		counts[author]++
		prevSigner = author
		chain.headers = append(chain.headers, sealed.Header())
	}

	for _, s := range []common.Address{signerA, signerB, signerC} {
		if counts[s] != 2 {
			t.Errorf("signer %s signed %d blocks, want 2", s.Hex(), counts[s])
		}
		// AllCliqueProtocolChanges has HafthorBlock=nil, so full BlockReward goes to signer each block.
		wantBalance := new(big.Int).Mul(BlockReward, big.NewInt(2))
		if got := stateDB.GetBalance(s); got.Cmp(wantBalance) != 0 {
			t.Errorf("signer %s balance = %v, want %v", s.Hex(), got, wantBalance)
		}
	}
}

func TestMultiSignerPartialSetAndCooldown(t *testing.T) {
	pool := newTesterAccountPool()
	type namedSigner struct {
		name string
		addr common.Address
	}
	all := []namedSigner{
		{name: "A", addr: pool.address("A")},
		{name: "B", addr: pool.address("B")},
		{name: "C", addr: pool.address("C")},
		{name: "D", addr: pool.address("D")},
		{name: "E", addr: pool.address("E")},
	}
	// Sort lexicographically so the first two signers are deterministically eligible
	// at blocks 1 and 2 under CalcDifficulty's address tie-breaker (lastSigned == 0).
	sort.Slice(all, func(i, j int) bool {
		return bytes.Compare(all[i].addr[:], all[j].addr[:]) < 0
	})
	signerA, signerB := all[0].addr, all[1].addr
	signerAddrs := []common.Address{all[0].addr, all[1].addr, all[2].addr, all[3].addr, all[4].addr}
	unauthorized := pool.address("U")

	db := ethdb.NewMemDatabase()
	gspec := &core.Genesis{
		Config:    params.AllCliqueProtocolChanges,
		Timestamp: 1,
		ExtraData: ExtraEnsureVanity(nil),
		Signers:   signerAddrs,
		Voters:    signerAddrs,
		Signer:    make([]byte, signatureLength),
	}
	genesis := gspec.MustCommit(db)

	engine := New(&params.CliqueConfig{Period: 1, Epoch: 30000}, db)
	// Configure 2 authorized local signers plus 1 unauthorized key (should be ignored while authorized ones exist).
	engine.AuthorizeMulti(map[common.Address]consensus.SignerFn{
		signerA:      pool.signFn(all[0].name),
		signerB:      pool.signFn(all[1].name),
		unauthorized: pool.signFn("U"),
	})

	chain := &mockAPIChainReader{headers: []*types.Header{genesis.Header()}}

	// With 5 signers, each signer enters cooldown for n/2 = 2 blocks after signing.
	// Block 1: both A and B are eligible; A (lowest address) signs.
	// Block 2: B is still eligible and signs.
	// Block 3: both A and B signed in blocks 1 and 2 (next eligible blocks are 4 and 5), so Prepare must return ErrIneligibleSigner.
	signed := make(map[common.Address]bool)
	for blockNum := uint64(1); blockNum <= 2; blockNum++ {
		parent := chain.headers[blockNum-1]
		header := &types.Header{
			Number:     big.NewInt(int64(blockNum)),
			ParentHash: parent.Hash(),
			UncleHash:  types.EmptyUncleHash,
			GasLimit:   parent.GasLimit,
		}
		if err := engine.Prepare(chain, header); err != nil {
			t.Fatalf("block %d: unexpected Prepare error: %v", blockNum, err)
		}
		header.Time = big.NewInt(int64(blockNum + 1))
		block := types.NewBlockWithHeader(header)
		sealed, _, err := engine.Seal(chain, block, make(chan struct{}))
		if err != nil {
			t.Fatalf("block %d: Seal failed: %v", blockNum, err)
		}
		if err := engine.VerifyHeader(chain, sealed.Header()); err != nil {
			t.Fatalf("block %d: VerifyHeader failed: %v", blockNum, err)
		}
		author, err := engine.Author(sealed.Header())
		if err != nil {
			t.Fatalf("block %d: Author failed: %v", blockNum, err)
		}
		signed[author] = true
		chain.headers = append(chain.headers, sealed.Header())
	}
	if !signed[signerA] || !signed[signerB] {
		t.Fatalf("expected both local signers A and B to sign, got %v", signed)
	}

	// Block 3: both local signers are in cooldown.
	header3 := &types.Header{
		Number:     big.NewInt(3),
		ParentHash: chain.headers[2].Hash(),
		GasLimit:   chain.headers[2].GasLimit,
	}
	if err := engine.Prepare(chain, header3); err != ErrIneligibleSigner {
		t.Fatalf("block 3: expected ErrIneligibleSigner, got %v", err)
	}

	// Seal with unset Coinbase while all authorized local signers are in cooldown
	// should wait on stop and return (nil, nil, nil) instead of an unauthorized error.
	stopCh := make(chan struct{})
	close(stopCh)
	header3Cooldown := &types.Header{
		Number:     big.NewInt(3),
		ParentHash: chain.headers[2].Hash(),
		GasLimit:   chain.headers[2].GasLimit,
		Difficulty: big.NewInt(3),
		Time:       big.NewInt(4),
	}
	sealed, until, err := engine.Seal(chain, types.NewBlockWithHeader(header3Cooldown), stopCh)
	if err != nil || sealed != nil || until != nil {
		t.Fatalf("block 3 cooldown Seal: expected (nil, nil, nil), got (%v, %v, %v)", sealed, until, err)
	}

	// Seal with an explicit Coinbase not in local signers must fail rather than
	// silently falling back to another local signer.
	header1Mismatch := &types.Header{
		Number:     big.NewInt(1),
		ParentHash: genesis.Hash(),
		GasLimit:   genesis.GasLimit(),
		Coinbase:   all[2].addr,
		Difficulty: big.NewInt(3),
		Time:       big.NewInt(2),
	}
	if _, _, err := engine.Seal(chain, types.NewBlockWithHeader(header1Mismatch), make(chan struct{})); err == nil {
		t.Fatalf("expected Seal to reject block whose Coinbase is not a configured local signer")
	}

	// Authorize / AuthorizeMulti must ignore nil signing functions.
	engine.AuthorizeMulti(map[common.Address]consensus.SignerFn{
		signerA: nil,
	})
	engine.lock.RLock()
	nilCount := len(engine.signers)
	engine.lock.RUnlock()
	if nilCount != 0 {
		t.Fatalf("expected AuthorizeMulti to ignore nil signer fn, got %d signers", nilCount)
	}

	// If only unauthorized signers are configured, Prepare should return an authorization error.
	engine.AuthorizeMulti(map[common.Address]consensus.SignerFn{
		unauthorized: pool.signFn("U"),
	})
	if err := engine.Prepare(chain, header3); err == nil || err == ErrIneligibleSigner {
		t.Fatalf("expected unauthorized error, got %v", err)
	}
}

func TestSingleSignerAndPendingBackwardsCompat(t *testing.T) {
	pool := newTesterAccountPool()
	// Sort so signerA < signerB and signerA is deterministically eligible for block 1.
	names := []string{"A", "B"}
	sort.Slice(names, func(i, j int) bool {
		a, b := pool.address(names[i]), pool.address(names[j])
		return bytes.Compare(a[:], b[:]) < 0
	})
	signerA, signerB := pool.address(names[0]), pool.address(names[1])
	customPayout := pool.address("P")

	db := ethdb.NewMemDatabase()
	gspec := &core.Genesis{
		Config:    params.AllCliqueProtocolChanges,
		Timestamp: 1,
		ExtraData: ExtraEnsureVanity(nil),
		Signers:   []common.Address{signerA, signerB},
		Voters:    []common.Address{signerA, signerB},
		Signer:    make([]byte, signatureLength),
	}
	genesis := gspec.MustCommit(db)
	chain := &mockAPIChainReader{headers: []*types.Header{genesis.Header()}}

	engine := New(&params.CliqueConfig{Period: 1, Epoch: 30000}, db)

	// 1. Single-signer mode preserves an explicit custom header.Coinbase in Prepare and Seal.
	engine.Authorize(signerA, pool.signFn(names[0]))
	header := &types.Header{
		Number:     big.NewInt(1),
		ParentHash: genesis.Hash(),
		UncleHash:  types.EmptyUncleHash,
		GasLimit:   genesis.GasLimit(),
		Coinbase:   customPayout,
	}
	if err := engine.Prepare(chain, header); err != nil {
		t.Fatalf("single-signer Prepare failed: %v", err)
	}
	if header.Coinbase != customPayout {
		t.Fatalf("single-signer Prepare overwrote Coinbase: got %s, want %s", header.Coinbase.Hex(), customPayout.Hex())
	}
	header.Time = big.NewInt(2)
	sealed, _, err := engine.Seal(chain, types.NewBlockWithHeader(header), make(chan struct{}))
	if err != nil {
		t.Fatalf("single-signer Seal failed: %v", err)
	}
	author, err := engine.Author(sealed.Header())
	if err != nil || author != signerA {
		t.Fatalf("expected author %s, got %s (err=%v)", signerA.Hex(), author.Hex(), err)
	}

	// 2. Single-signer mode preserves zero Coinbase for stopped/pending blocks.
	pendingSingle := &types.Header{
		Number:     big.NewInt(1),
		ParentHash: genesis.Hash(),
		GasLimit:   genesis.GasLimit(),
	}
	if err := engine.Prepare(chain, pendingSingle); err != nil {
		t.Fatalf("single-signer pending Prepare failed: %v", err)
	}
	if pendingSingle.Coinbase != (common.Address{}) {
		t.Fatalf("expected zero Coinbase for pending block, got %s", pendingSingle.Coinbase.Hex())
	}

	// 3. Multi-signer mode preserves zero Coinbase when stopped/pending,
	//    and updates Coinbase to the active signer when non-zero (actively mining).
	engine.AuthorizeMulti(map[common.Address]consensus.SignerFn{
		signerA: pool.signFn(names[0]),
		signerB: pool.signFn(names[1]),
	})
	pendingMulti := &types.Header{
		Number:     big.NewInt(1),
		ParentHash: genesis.Hash(),
		GasLimit:   genesis.GasLimit(),
	}
	if err := engine.Prepare(chain, pendingMulti); err != nil {
		t.Fatalf("multi-signer pending Prepare failed: %v", err)
	}
	if pendingMulti.Coinbase != (common.Address{}) {
		t.Fatalf("expected zero Coinbase for multi-signer pending block, got %s", pendingMulti.Coinbase.Hex())
	}

	miningMulti := &types.Header{
		Number:     big.NewInt(1),
		ParentHash: genesis.Hash(),
		GasLimit:   genesis.GasLimit(),
		Coinbase:   customPayout,
	}
	if err := engine.Prepare(chain, miningMulti); err != nil {
		t.Fatalf("multi-signer mining Prepare failed: %v", err)
	}
	if miningMulti.Coinbase != signerA {
		t.Fatalf("expected multi-signer mining Prepare to set Coinbase to active signer %s, got %s", signerA.Hex(), miningMulti.Coinbase.Hex())
	}
}
