package e2e

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"math/big"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/txbuilder"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

const (
	boostAfterBlocks  = 3
	cancelAfterBlocks = 6

	stuckPayoutSats = int64(1_000_000)

	// the relayer looks at the chain every second in these tests: it has seen a block after that
	relayerSettleTime = 5 * time.Second

	// what a transaction in the mempool is, see stuckBatch.mempool
	roleBatch       = "batch"
	roleBatchChild  = "batch child"
	roleCancel      = "cancel"
	roleCancelChild = "cancel child"
	roleOther       = "other"
)

// stuckBatchSystem is the running system the scenarios of Test_SkylineBitcoin_StuckBatch share, one after
// another. Its user has wBTC on Prime for a payout in each of them.
type stuckBatchSystem struct {
	ctx  context.Context
	apex *cardanofw.ApexSystem
	btc  *cardanofw.TestBitcoinChain
	node *btcfw.Node
	user *cardanofw.TestApexUser
}

// stuckBatch is a batch of one scenario that waits in the mempool. No block is mined but by the test. Its
// checks look only at what has happened since the scenario began.
type stuckBatch struct {
	*stuckBatchSystem

	// logStart is the length of the relayer log, and spentBefore are the bridge transactions, of the
	// scenarios before
	logStart    int
	spentBefore map[string]bool

	payout bitcoinPayout

	batchID uint64
	txid    string
	hSubmit int64
	// wBTCLeft is what the user has left on Prime after the request
	wBTCLeft *big.Int
}

type stuckBatchOptions struct {
	// blockInterval is the time between the empty blocks mined until the batch is there
	blockInterval time.Duration
	// receiver is the address of the payout, a new one when it is empty
	receiver func(node *btcfw.Node) string
	// beforeStuck runs while the background miner still runs
	beforeStuck func(node *btcfw.Node)
}

// setupBoostSkyline is setupBitcoinSkyline with a relayer that looks at the chain every second. With the
// default of 30 seconds it would miss the blocks between the boost and the cancel.
func setupBoostSkyline(
	t *testing.T, ctx context.Context, change func(config *cardanofw.TestBitcoinChainConfig),
) (*cardanofw.ApexSystem, *cardanofw.TestBitcoinChain) {
	t.Helper()

	bitcoinConfig := cardanofw.NewBitcoinChainConfig(true)
	bitcoinConfig.ConfirmationBlockCount = 2
	change(bitcoinConfig)

	apex := cardanofw.SetupAndRunSkylineBridge(
		t, ctx,
		cardanofw.WithAPIKey("test_api_key"),
		cardanofw.WithBitcoinConfig(bitcoinConfig),
		cardanofw.WithBitcoinInValidatorComponents(true),
		cardanofw.WithUserCnt(1),
		cardanofw.WithCustomConfigHandlers(nil, func(_ *cardanofw.ApexSystem, mp map[string]interface{}) {
			cardanofw.GetMapFromInterfaceKey(
				mp, "chains", cardanofw.ChainIDBitcoin, "config", "stuckTx")["pollIntervalSeconds"] = 1
		}, nil, nil),
	)

	btc, err := apex.GetBitcoinChain()
	require.NoError(t, err)

	return apex, btc
}

// newStuckBatch requests one payout, whose batch the test keeps out of the blocks.
func (system *stuckBatchSystem) newStuckBatch(t *testing.T, options stuckBatchOptions) *stuckBatch {
	t.Helper()

	ctx, apex, btc := system.ctx, system.apex, system.btc
	s := &stuckBatch{stuckBatchSystem: system, spentBefore: map[string]bool{}}

	log, err := apex.GetRelayerLog()
	require.NoError(t, err)

	s.logStart = len(log)

	spends, err := btc.BridgeSpends(ctx)
	require.NoError(t, err)

	for _, spend := range spends {
		s.spentBefore[spend.TxID] = true
	}

	var receiver string

	if options.receiver != nil {
		receiver = options.receiver(s.node)
	}

	if options.beforeStuck != nil {
		options.beforeStuck(s.node)
	}

	// the next transaction in the mempool has to be the batch
	require.Eventually(t, func() bool {
		mempool, err := s.node.Mempool(ctx)

		return err == nil && len(mempool) == 0
	}, 2*time.Minute, 200*time.Millisecond, "the mempool is not empty before the scenario")

	s.node.StopMiner()

	if receiver != "" {
		s.payout = requestBitcoinPayoutTo(t, ctx, apex, s.user, receiver, stuckPayoutSats)
	} else {
		s.payout = requestBitcoinPayout(t, ctx, apex, btc, s.user, stuckPayoutSats)
	}

	interval := options.blockInterval
	if interval == 0 {
		interval = btcfw.DefaultMineInterval
	}

	s.txid = waitForStuckBatch(t, ctx, btc, interval)

	require.Eventually(t, func() bool {
		height, found, err := apex.GetBitcoinSubmitHeight(s.txid)
		s.hSubmit = height

		return err == nil && found
	}, 30*time.Second, 200*time.Millisecond, "the relayer has not logged the batch %s", s.txid)

	s.batchID, err = apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	s.wBTCLeft = s.wrappedBalance(t)

	fmt.Printf("batch %d is in the mempool, submitted at %d: %s\n", s.batchID, s.hSubmit, s.txid)

	return s
}

// offset is how many blocks were mined since the batch was submitted.
func (s *stuckBatch) offset(t *testing.T) int64 {
	t.Helper()

	height, err := s.node.BlockCount(s.ctx)
	require.NoError(t, err)

	return height - s.hSubmit
}

// relayerLog is what the relayer has logged in this scenario.
func (s *stuckBatch) relayerLog(t *testing.T) string {
	t.Helper()

	log, err := s.apex.GetRelayerLog()
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(log), s.logStart, "the relayer log was truncated")

	return log[s.logStart:]
}

// spends are the bridge transactions mined in this scenario.
func (s *stuckBatch) spends(t *testing.T) []cardanofw.BitcoinBridgeSpend {
	t.Helper()

	spends, err := s.btc.BridgeSpends(s.ctx)
	require.NoError(t, err)

	return slices.DeleteFunc(spends, func(spend cardanofw.BitcoinBridgeSpend) bool { return s.spentBefore[spend.TxID] })
}

func (s *stuckBatch) getTx(t *testing.T, txid string) *wire.MsgTx {
	t.Helper()

	hash, err := chainhash.NewHashFromStr(txid)
	require.NoError(t, err)

	tx, err := s.node.Provider().GetTx(s.ctx, *hash)
	require.NoError(t, err)

	return tx
}

// mempool returns the txids in the mempool by what they are. The relayer can replace a transaction
// between the listing and the look at it, then the mempool is listed again.
func (s *stuckBatch) mempool(t *testing.T) (result map[string][]string) {
	t.Helper()

	require.Eventually(t, func() bool {
		var err error

		result, err = s.mempoolOnce()

		return err == nil
	}, 30*time.Second, 200*time.Millisecond, "the mempool cannot be read")

	return result
}

func (s *stuckBatch) mempoolOnce() (map[string][]string, error) {
	txids, err := s.node.Mempool(s.ctx) // parents before children
	if err != nil {
		return nil, err
	}

	roleOf := map[string]string{}
	result := map[string][]string{}

	for _, txid := range txids {
		hash, err := chainhash.NewHashFromStr(txid)
		if err != nil {
			return nil, err
		}

		tx, err := s.node.Provider().GetTx(s.ctx, *hash)
		if err != nil {
			return nil, err
		}

		role := roleOther

		for _, in := range tx.TxIn {
			if parent, ok := roleOf[in.PreviousOutPoint.Hash.String()]; ok && parent != roleOther {
				role = parent + " child"
			}
		}

		for _, out := range tx.TxOut {
			if _, ok := txbuilder.ParseBatchTag(out.PkScript); ok {
				role = roleBatch
			}

			if _, ok := txbuilder.ParseCancelTag(out.PkScript); ok {
				role = roleCancel
			}
		}

		roleOf[txid] = role
		result[role] = append(result[role], txid)
	}

	return result, nil
}

// roles lists the roles of a mempool, one entry for each transaction, without the other transactions.
func roles(mempool map[string][]string) []string {
	var result []string

	for role, txids := range mempool {
		if role != roleOther {
			result = append(result, slices.Repeat([]string{role}, len(txids))...)
		}
	}

	slices.Sort(result)

	return result
}

// waitMempool waits until the transactions of the bridge in the mempool have exactly the given roles.
func (s *stuckBatch) waitMempool(t *testing.T, want ...string) map[string][]string {
	t.Helper()

	slices.Sort(want)

	var mempool map[string][]string

	for start := time.Now().UTC(); time.Since(start) < time.Minute; time.Sleep(500 * time.Millisecond) {
		if mempool = s.mempool(t); slices.Equal(want, roles(mempool)) {
			fmt.Printf("%d blocks after the batch was submitted: %v\n", s.offset(t), mempool)

			return mempool
		}
	}

	require.FailNow(t, "unexpected mempool", "%d blocks after the batch was submitted: want %v, got %v",
		s.offset(t), want, mempool)

	return nil
}

// emptyBlocksTo mines empty blocks until the given number of blocks after the batch was submitted. After
// each the relayer must have left the transactions of the bridge as they are.
func (s *stuckBatch) emptyBlocksTo(t *testing.T, offset int64) {
	t.Helper()

	before := s.mempool(t)

	for s.offset(t) < offset {
		s.emptyBlock(t)
		time.Sleep(relayerSettleTime)
		require.Equal(t, before, s.mempool(t), "%d blocks after the batch was submitted", s.offset(t))
	}
}

func (s *stuckBatch) emptyBlock(t *testing.T) {
	t.Helper()

	_, err := s.node.MineOnly(s.ctx, nil)
	require.NoError(t, err)
}

// boost mines up to the boost: before it nothing may happen, and then the batch must have one child.
func (s *stuckBatch) boost(t *testing.T) map[string][]string {
	t.Helper()

	require.Less(t, s.offset(t), int64(boostAfterBlocks))
	s.emptyBlocksTo(t, boostAfterBlocks-1)
	s.emptyBlock(t)

	return s.waitMempool(t, roleBatch, roleBatchChild)
}

func (s *stuckBatch) confirmations(t *testing.T, txid string) int64 {
	t.Helper()

	confirmations, err := s.node.TxConfirmations(s.ctx, txid)
	require.NoError(t, err)

	return confirmations
}

func (s *stuckBatch) requireLastBatch(t *testing.T, id uint64) {
	t.Helper()

	last, err := s.apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)
	require.Equal(t, id, last)
}

// requireExecuted checks that the stuck batch itself has paid: no cancel, no refund and no other batch,
// also after many more blocks.
func (s *stuckBatch) requireExecuted(t *testing.T) {
	t.Helper()

	require.Positive(t, s.confirmations(t, s.txid), "the batch is not mined")

	s.node.StartMiner(btcfw.DefaultMineInterval)
	waitForBitcoinPayout(t, s.ctx, s.apex, s.payout)
	s.waitExecuted(t)

	time.Sleep(time.Minute) // a cancel or another batch would come well before

	requirePayouts(t, s.spends(t), s.payout)
	s.requireLastBatch(t, s.batchID)
	require.Equal(t, s.wBTCLeft, s.wrappedBalance(t), "the request was refunded")

	require.NotContains(t, s.relayerLog(t), "refused as a replacement")
}

// failureClaimed reports whether a validator has claimed that the batch failed because of the cancel.
func (s *stuckBatch) failureClaimed(t *testing.T, cancel string) bool {
	t.Helper()

	for i := range s.apex.GetValidatorsCount() {
		content, err := os.ReadFile(s.apex.GetValidator(t, i).GetValidatorComponentsLog())
		require.NoError(t, err)

		if regexp.MustCompile(`Added BatchExecutionFailedClaim: .*cancelTxHash=` + cancel).Match(content) {
			return true
		}
	}

	return false
}

func (s *stuckBatch) wrappedBalance(t *testing.T) *big.Int {
	t.Helper()

	tokens, err := s.apex.GetBridgingTokensInfo(cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, cardanofw.WBTCTokenID)
	require.NoError(t, err)

	balance, err := s.apex.GetBalanceWithTokenName(s.ctx, s.user, cardanofw.ChainIDPrime, tokens.SrcTokenName)
	require.NoError(t, err)

	return balance[tokens.SrcTokenName]
}

// waitExecuted waits until the bridge says that the request is executed.
func (s *stuckBatch) waitExecuted(t *testing.T) {
	t.Helper()

	apiURL, err := s.apex.GetBridgingAPI()
	require.NoError(t, err)

	requestURL := fmt.Sprintf("%s/api/BridgingRequestState/Get?chainId=%s&txHash=%s",
		apiURL, cardanofw.ChainIDPrime, s.payout.txHash)

	require.Eventually(t, func() bool {
		state, err := cardanofw.GetBridgingRequestState(s.ctx, requestURL, "test_api_key")

		return err == nil && state.Status == cardanofw.BatchStateExecuted
	}, 3*time.Minute, time.Second, "the request is not executed")
}

// requireCancelled follows a cancel that has just been mined. The batch may fail only when the cancel has
// all its confirmations, and then the request is paid once, by one new batch.
func (s *stuckBatch) requireCancelled(t *testing.T, cancel string) {
	t.Helper()

	required := int64(s.btc.Config().ConfirmationBlockCount)

	require.Equal(t, int64(1), s.confirmations(t, cancel), "the cancel is not mined")

	for confirmations := int64(1); confirmations < required; confirmations++ {
		time.Sleep(3 * relayerSettleTime)
		s.requireLastBatch(t, s.batchID)
		require.False(t, s.failureClaimed(t, cancel), "the batch failed after %d confirmations", confirmations)
		require.Empty(t, roles(s.mempool(t)), "after %d confirmations of the cancel", confirmations)
		s.emptyBlock(t)
	}

	fmt.Printf("the cancel has %d confirmations\n", required)

	// no block is mined until the claim, so it comes at exactly this depth
	require.Eventually(t, func() bool { return s.failureClaimed(t, cancel) }, 2*time.Minute, time.Second,
		"the batch has not failed although its cancel is confirmed")
	s.node.StartMiner(btcfw.DefaultMineInterval)
	waitForBitcoinPayout(t, s.ctx, s.apex, s.payout)
	s.waitExecuted(t)

	time.Sleep(time.Minute) // a second new batch would come well before
	s.requireLastBatch(t, s.batchID+1)

	var (
		batches, cancels []uint64
		paid             []int64
	)

	for _, spend := range s.spends(t) {
		batches = append(batches, spend.BatchTags...)
		cancels = append(cancels, spend.CancelTags...)
		paid = append(paid, spend.PayoutSats...)
	}

	require.Equal(t, []uint64{s.batchID}, cancels)
	require.Equal(t, []uint64{s.batchID + 1}, batches)
	require.Equal(t, []int64{s.payout.sats}, paid, "the request must be paid exactly once")
	require.Equal(t, s.wBTCLeft, s.wrappedBalance(t), "the request was refunded")
}

// Test_SkylineBitcoin_StuckBatch keeps a batch out of the blocks in different ways and follows the boost and
// the cancel of the relayer. The scenarios share one system, because most of their time was its start. A
// scenario leaves its batch settled, a new payout begins the next one, and after a failure the others do not
// run. One of them runs alone with -run 'SkylineBitcoin_StuckBatch/Pinning'.
func Test_SkylineBitcoin_StuckBatch(t *testing.T) {
	scenarios := []struct {
		name string
		run  func(t *testing.T, system *stuckBatchSystem)
		// always runs also where the redundant tests are skipped
		always bool
	}{
		// first, because its fee rates count on a node without a fee estimate
		{name: "FeeSpike", run: scenarioFeeSpike},
		{name: "CancelReplacesBoostedBatch", run: scenarioCancelReplacesBoostedBatch, always: true},
		{name: "Pinning", run: scenarioPinning},
		{name: "BoostConfirms", run: scenarioBoostConfirms},
		{name: "StuckBatchRebroadcast", run: scenarioStuckBatchRebroadcast},
		{name: "RelayerRestart", run: scenarioRelayerRestart},
		{name: "PreSignedCancel", run: scenarioPreSignedCancel},
		// last, because it leaves transactions with a very high fee rate in the blocks
		{name: "BoostThenCancel", run: scenarioBoostThenCancel},
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBoostSkyline(t, ctx, func(config *cardanofw.TestBitcoinChainConfig) {
		config.ConfirmationBlockCount = 4 // so that a cancel is seen before it is final
		config.ExtraNodeArgs = btcfw.SmallBlocksArgs()
	})

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	system := &stuckBatchSystem{ctx: ctx, apex: apex, btc: btc, node: btc.Node(), user: apex.Users[0]}

	bridgeToPrime(t, ctx, apex, system.user, int64(len(scenarios)+2)*stuckPayoutSats)

	for _, scenario := range scenarios {
		passed := t.Run(scenario.name, func(t *testing.T) {
			if !scenario.always && cardanofw.ShouldSkipE2RRedundantTests() {
				t.Skip()
			}

			scenario.run(t, system)
			require.True(t, apex.ApexBridgeProcessesRunning())
		})
		require.True(t, passed, "the system is in an unknown state, the scenarios after %s do not run", scenario.name)
	}
}

// scenarioFeeSpike fills the blocks with transactions that pay more than the batch, but less
// than the batch with its boost. The batch stays out until the relayer boosts it, and is in the very next
// block then.
func scenarioFeeSpike(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	// the batch pays 1.2 sat/vB, and without a fee estimate the boost makes it 1.8
	const spikeFeeRate = 1.5

	var coins []btcfw.WalletCoin

	s := system.newStuckBatch(t, stuckBatchOptions{
		beforeStuck: func(node *btcfw.Node) {
			var err error

			coins, err = node.NewBlockFillers(ctx, boostAfterBlocks+2)
			require.NoError(t, err)
		},
	})

	_, err := s.node.FillBlocks(ctx, coins, spikeFeeRate)
	require.NoError(t, err)

	for s.offset(t) < boostAfterBlocks {
		require.Equal(t, []string{roleBatch}, roles(s.mempool(t)), "%d blocks after", s.offset(t))

		_, err := s.node.Mine(ctx, 1) // the node chooses what is in the block
		require.NoError(t, err)

		if s.offset(t) < boostAfterBlocks {
			time.Sleep(relayerSettleTime)
		}
	}

	boosted := s.waitMempool(t, roleBatch, roleBatchChild)
	require.NotEmpty(t, boosted[roleOther], "the spike is over before the boost")

	_, err = s.node.Mine(ctx, 1)
	require.NoError(t, err)
	require.Positive(t, s.confirmations(t, boosted[roleBatchChild][0]))
	require.NotEmpty(t, s.mempool(t)[roleOther], "the batch was mined because the spike was over")

	s.requireExecuted(t)
}

// scenarioPinning lets the receiver spend the output of the stuck batch in a child with a low
// fee. A TRUC transaction has one unconfirmed child at most, so this one stands in the way of the boost.
// The boost must evict it.
func scenarioPinning(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	const trucVersion = 3

	var receiver, back string

	s := system.newStuckBatch(t, stuckBatchOptions{receiver: func(node *btcfw.Node) string {
		require.NoError(t, node.WalletCall(ctx, "getnewaddress", &receiver, "", "bech32"))
		require.NoError(t, node.WalletCall(ctx, "getnewaddress", &back, "", "bech32"))

		return receiver
	}})

	vout := slices.IndexFunc(s.getTx(t, s.txid).TxOut, func(out *wire.TxOut) bool { return out.Value == s.payout.sats })
	require.NotEqual(t, -1, vout)

	var raw string

	require.NoError(t, s.node.Call(ctx, "createrawtransaction", &raw,
		[]any{map[string]any{"txid": s.txid, "vout": vout}}, []any{map[string]any{back: "0.00999850"}}))

	rawBytes, err := hex.DecodeString(raw)
	require.NoError(t, err)

	pin := new(wire.MsgTx)
	require.NoError(t, pin.DeserializeNoWitness(bytes.NewReader(rawBytes)))

	pin.Version = trucVersion

	var buffer bytes.Buffer

	require.NoError(t, pin.SerializeNoWitness(&buffer))

	var signed struct {
		Hex      string `json:"hex"`
		Complete bool   `json:"complete"`
	}

	require.NoError(t, s.node.WalletCall(ctx, "signrawtransactionwithwallet", &signed, hex.EncodeToString(buffer.Bytes())))
	require.True(t, signed.Complete)

	var pinTxID string

	require.NoError(t, s.node.Call(ctx, "sendrawtransaction", &pinTxID, signed.Hex))
	require.Equal(t, []string{pinTxID}, s.waitMempool(t, roleBatch, roleBatchChild)[roleBatchChild])

	// up to the boost the child of the receiver stays
	s.emptyBlocksTo(t, boostAfterBlocks-1)
	s.emptyBlock(t)

	require.Eventually(t, func() bool {
		return !slices.Contains(s.mempool(t)[roleBatchChild], pinTxID)
	}, time.Minute, 500*time.Millisecond, "the child of the receiver is still in the way of the boost")

	boosted := s.waitMempool(t, roleBatch, roleBatchChild)
	require.Equal(t, []string{s.txid}, boosted[roleBatch])

	_, err = s.node.Mine(ctx, 1)
	require.NoError(t, err)
	require.Positive(t, s.confirmations(t, boosted[roleBatchChild][0]))

	s.requireExecuted(t)
}

// scenarioBoostConfirms mines the boosted batch before the cancel is due: there is no cancel.
func scenarioBoostConfirms(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	s := system.newStuckBatch(t, stuckBatchOptions{})

	boosted := s.boost(t)

	// one block before the cancel the boosted batch is still there, unchanged
	s.emptyBlocksTo(t, cancelAfterBlocks-1)

	_, err := s.node.Mine(ctx, 1)
	require.NoError(t, err)
	require.Positive(t, s.confirmations(t, boosted[roleBatchChild][0]))

	s.requireExecuted(t)

	log := s.relayerLog(t)
	require.NotContains(t, log, "cancelling it")
}

// scenarioBoostThenCancel fills the blocks with transactions that pay more than the relayer may
// spend on a boost. The batch is boosted, stays out all the same, and is cancelled.
func scenarioBoostThenCancel(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	const (
		spikeFeeRate = 200 // the boost and a new batch pay 120 sat/vB at most
		spikeBlocks  = cancelAfterBlocks + 2
	)

	var coins []btcfw.WalletCoin

	s := system.newStuckBatch(t, stuckBatchOptions{
		beforeStuck: func(node *btcfw.Node) {
			var err error

			coins, err = node.NewBlockFillers(ctx, spikeBlocks)
			require.NoError(t, err)
		},
	})

	_, err := s.node.FillBlocks(ctx, coins, spikeFeeRate)
	require.NoError(t, err)

	mineTo := func(offset int64) {
		t.Helper()

		for s.offset(t) < offset {
			_, err := s.node.Mine(ctx, 1) // the node chooses what is in the block
			require.NoError(t, err)

			time.Sleep(relayerSettleTime)
		}
	}

	mineTo(boostAfterBlocks - 1)
	s.waitMempool(t, roleBatch)
	mineTo(boostAfterBlocks)
	s.waitMempool(t, roleBatch, roleBatchChild)
	mineTo(cancelAfterBlocks - 1)
	s.waitMempool(t, roleBatch, roleBatchChild)
	mineTo(cancelAfterBlocks)

	cancel := s.waitMempool(t, roleCancel, roleCancelChild)[roleCancel][0]

	// the spike ends and the cancel is mined
	for range spikeBlocks {
		_, err := s.node.Mine(ctx, 1)
		require.NoError(t, err)

		if s.confirmations(t, cancel) > 0 {
			break
		}

		time.Sleep(relayerSettleTime)
	}

	s.requireCancelled(t, cancel)
}

// scenarioCancelReplacesBoostedBatch has the batch and its boost in the mempool when the cancel
// is due. They pay more than the cancel alone, so the relayer must send it with a child of its own, and the
// node must take the two in place of the batch and its boost.
func scenarioCancelReplacesBoostedBatch(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	s := system.newStuckBatch(t, stuckBatchOptions{})

	s.boost(t)
	s.emptyBlocksTo(t, cancelAfterBlocks-1)
	s.emptyBlock(t)

	// the batch and its boost are gone
	replaced := s.waitMempool(t, roleCancel, roleCancelChild)

	log := s.relayerLog(t)
	require.Contains(t, log, "cancel_b alone was refused, trying it with a CPFP child")
	require.Contains(t, log, "cancel_b child accepted")

	_, err := s.node.Mine(ctx, 1)
	require.NoError(t, err)

	s.requireCancelled(t, replaced[roleCancel][0])
}

// scenarioPreSignedCancel sends the cancel the validators have signed together with the batch.
// Up to its lock time the node must refuse it, or anybody who has it could cancel the batch at once.
func scenarioPreSignedCancel(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	// the lock time counts from the height at which the batch was built, so few blocks may come between
	// that and its submission
	s := system.newStuckBatch(t, stuckBatchOptions{blockInterval: 25 * time.Second})

	require.NoError(t, s.apex.StopRelayer())

	submission, err := s.apex.ReadBitcoinSubmission()
	require.NoError(t, err)
	require.Equal(t, s.txid, submission.TxID)

	cancel := new(wire.MsgTx)
	require.NoError(t, cancel.Deserialize(bytes.NewReader(submission.CancelRawTx)))

	send := func() error {
		return s.node.Call(ctx, "sendrawtransaction", nil, hex.EncodeToString(submission.CancelRawTx))
	}

	refused := 0

	for {
		height, err := s.node.BlockCount(ctx)
		require.NoError(t, err)

		if height >= int64(cancel.LockTime) {
			break
		}

		require.ErrorContains(t, send(), "non-final", "at height %d, the lock time is %d", height, cancel.LockTime)

		refused++

		s.emptyBlock(t)
	}

	require.Positive(t, refused, "the lock time was over before the batch was submitted")
	fmt.Printf("the node refused the cancel at %d heights before its lock time %d\n", refused, cancel.LockTime)

	require.NoError(t, send())
	require.Equal(t, []string{cancel.TxHash().String()}, s.waitMempool(t, roleCancel)[roleCancel])

	_, err = s.node.Mine(ctx, 1)
	require.NoError(t, err)
	require.NoError(t, s.apex.StartRelayer(ctx))

	s.requireCancelled(t, cancel.TxHash().String())
}

// scenarioStuckBatchRebroadcast mines the original batch while the cancel is already in the
// mempool, as a miner that has never seen the cancel would. The batch has paid, so it must count as
// executed: no failure, no new batch and no refund.
func scenarioStuckBatchRebroadcast(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	s := system.newStuckBatch(t, stuckBatchOptions{})

	var batchTx string

	require.NoError(t, s.node.Call(ctx, "getrawtransaction", &batchTx, s.txid))

	s.boost(t)
	s.emptyBlocksTo(t, cancelAfterBlocks-1)
	s.emptyBlock(t)
	s.waitMempool(t, roleCancel, roleCancelChild)
	s.emptyBlocksTo(t, cancelAfterBlocks+2)

	_, err := s.node.MineOnly(ctx, []string{batchTx})
	require.NoError(t, err)

	s.waitMempool(t) // the cancel has lost its inputs
	s.requireExecuted(t)
}

// scenarioRelayerRestart restarts the relayer between the boost and the cancel. It must go on
// from what it has stored: no second boost, and the cancel at the same height.
func scenarioRelayerRestart(t *testing.T, system *stuckBatchSystem) {
	t.Helper()

	ctx := system.ctx

	s := system.newStuckBatch(t, stuckBatchOptions{})

	boosted := s.boost(t)

	s.emptyBlocksTo(t, boostAfterBlocks+1)

	require.NoError(t, s.apex.StopRelayer())
	require.NoError(t, s.apex.StartRelayer(ctx))
	time.Sleep(20 * time.Second)
	require.Equal(t, boosted, s.mempool(t), "after the restart")

	s.emptyBlocksTo(t, cancelAfterBlocks-1)

	log := s.relayerLog(t)
	require.Equal(t, 1, strings.Count(log, "stuck tx - boost accepted"))

	s.emptyBlock(t)

	cancel := s.waitMempool(t, roleCancel, roleCancelChild)[roleCancel][0]

	_, err := s.node.Mine(ctx, 1)
	require.NoError(t, err)

	s.requireCancelled(t, cancel)
}

// Test_SkylineBitcoin_FeePoolDepleted leaves the fee address without the BTC for the network fee. The
// request waits, without a batch and without a refund, until the address is topped up.
func Test_SkylineBitcoin_FeePoolDepleted(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	const (
		feePoolSats = int64(1_000)
		topUpSats   = int64(1_000_000)
		waitsFor    = 2 * time.Minute
	)

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBoostSkyline(t, ctx, func(config *cardanofw.TestBitcoinChainConfig) {
		config.FeeAddrFundSats = feePoolSats
	})

	defer func() {
		require.True(t, apex.ApexBridgeProcessesRunning())
	}()

	user := apex.Users[0]

	bridgeToPrime(t, ctx, apex, user, 5*stuckPayoutSats)

	batchBefore, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)

	payout := requestBitcoinPayout(t, ctx, apex, btc, user, stuckPayoutSats)

	require.Eventually(t, func() bool {
		content, err := os.ReadFile(apex.GetValidator(t, 0).GetValidatorComponentsLog())

		return err == nil && strings.Contains(string(content), "the Bitcoin fee address cannot pay the batch, top it up")
	}, 10*time.Minute, 2*time.Second, "no alert that the fee address is empty")

	wBTC, err := apex.GetBridgingTokensInfo(cardanofw.ChainIDPrime, cardanofw.ChainIDBitcoin, cardanofw.WBTCTokenID)
	require.NoError(t, err)

	left, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDPrime, wBTC.SrcTokenName)
	require.NoError(t, err)

	time.Sleep(waitsFor)

	batchID, err := apex.GetLastConfirmedBatchID(cardanofw.ChainIDBitcoin)
	require.NoError(t, err)
	require.Equal(t, batchBefore, batchID, "a batch that nobody can pay for")
	requireBitcoinPayouts(t, ctx, btc)

	balance, err := apex.GetBalanceWithTokenName(ctx, user, cardanofw.ChainIDPrime, wBTC.SrcTokenName)
	require.NoError(t, err)
	require.Equal(t, left[wBTC.SrcTokenName], balance[wBTC.SrcTokenName], "the request was refunded")

	_, err = btc.Node().Fund(ctx, btc.FeeAddress(), topUpSats)
	require.NoError(t, err)

	waitForBitcoinPayout(t, ctx, apex, payout)
	requireBitcoinPayouts(t, ctx, btc, payout)
}
