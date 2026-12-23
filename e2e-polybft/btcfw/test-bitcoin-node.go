package btcfw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	btccommon "github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/provider"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/testutil/regtest"
)

const (
	// CoinbaseMaturityBlocks is the number of blocks that must be mined before the first coinbase
	// output can be spent: 100 confirmations on top of the block that created it.
	CoinbaseMaturityBlocks = regtest.CoinbaseMaturity + 1

	// DefaultMineInterval is how often the background miner mines one block.
	DefaultMineInterval = 2 * time.Second

	// MinBitcoindVersion is the oldest bitcoind the tests support, as the getnetworkinfo "version"
	// number (Bitcoin Core 29.0 is 290000): the deposits and batches use TRUC transactions.
	MinBitcoindVersion = 290000

	rpcTimeout = 60 * time.Second

	// minerCallTimeout bounds one generatetoaddress of the background miner. StopMiner waits for a
	// call in flight, so it waits at most this long.
	minerCallTimeout = 15 * time.Second

	// providerRetryCount is generous because bitcoind runs one scantxoutset at a time and the
	// provider's GetUtxos is built on it.
	providerRetryCount = 120
	providerRetryWait  = 250 * time.Millisecond

	maxConfirmBlocks = 10
)

// NodeConfig configures a regtest bitcoind started by StartNode.
type NodeConfig struct {
	// MineInterval is the interval of the background miner. Zero means no background miner: the
	// test then mines every block itself (Mine, MineTo).
	MineInterval time.Duration
	// ExtraArgs are added to the bitcoind command line.
	ExtraArgs []string
}

// Node is a private bitcoind -regtest started for one test. It listens on a free RPC port and
// keeps its data in the test's temporary directory; both go away when the test ends or on Stop.
//
// The node, its wallets and the RPC client come from the bitcoin-infrastructure regtest package.
type Node struct {
	node     *regtest.Node
	provider *provider.BitcoindClient
	funder   *regtest.Client

	minerAddr string

	minerMu     sync.Mutex
	minerCancel context.CancelFunc
	minerDone   chan struct{}

	stopOnce sync.Once
	stopErr  error
}

// StartNode launches bitcoind -regtest and waits until its RPC answers. It mines the 101 blocks
// that make the first coinbase spendable, and starts the background miner when cfg.MineInterval
// is set. The node is stopped and its data directory removed when t ends.
func StartNode(t *testing.T, cfg NodeConfig) (*Node, error) {
	t.Helper()

	if err := CheckBitcoindBinary(); err != nil {
		return nil, err
	}

	// regtest.StartLocal fails the test when the node cannot be started and registers the
	// cleanup that stops the node. A bitcoind started with -regtest only ever uses the regtest chain.
	rn := regtest.StartLocal(t, cfg.ExtraArgs...)

	prov, err := provider.NewBitcoindClient(provider.BitcoindConfig{
		Network: btccommon.NetworkRegtest,
		URL:     rn.RPCURL,
		User:    rn.RPCUser,
		// The password is random for each run and the node is regtest-only and listens on the
		// loopback interface only. The library passes it to bitcoind with -rpcpassword, so it is
		// visible on the bitcoind command line; that is acceptable for such a node.
		Password: rn.RPCPassword,
		Retry:    provider.RetryConfig{RetryCount: providerRetryCount, RetryWait: providerRetryWait},
	})
	if err != nil {
		return nil, fmt.Errorf("bitcoind provider: %w", err)
	}

	n := &Node{
		node:     rn,
		provider: prov,
		funder:   rn.Client().WithWallet(regtest.FunderWalletName),
	}

	t.Cleanup(func() { _ = n.Stop() })

	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()

	var info struct {
		Version int `json:"version"`
	}

	if err := n.Call(ctx, "getnetworkinfo", &info); err != nil {
		return nil, fmt.Errorf("getnetworkinfo: %w", err)
	}

	if err := checkBitcoindVersion(info.Version); err != nil {
		return nil, err
	}

	if err := n.funder.Call(ctx, "getnewaddress", &n.minerAddr, "", "bech32m"); err != nil {
		return nil, fmt.Errorf("miner address: %w", err)
	}

	if _, err := n.Mine(ctx, CoinbaseMaturityBlocks); err != nil {
		return nil, fmt.Errorf("mine coinbase maturity blocks: %w", err)
	}

	if cfg.MineInterval > 0 {
		n.StartMiner(cfg.MineInterval)
	}

	return n, nil
}

// RPCURL returns the JSON-RPC URL of the node, for example http://127.0.0.1:43211.
func (n *Node) RPCURL() string { return n.node.RPCURL }

// RPCUser returns the RPC user of the node.
func (n *Node) RPCUser() string { return n.node.RPCUser }

// RPCPassword returns the RPC password of the node. It is random for each node; never log it.
func (n *Node) RPCPassword() string { return n.node.RPCPassword }

// RPCAuth returns "user:password", the format of apex-bridge generate-configs --btc-node-auth.
func (n *Node) RPCAuth() string { return n.node.RPCUser + ":" + n.node.RPCPassword }

// DataDir returns the data directory of the node.
func (n *Node) DataDir() string { return n.node.DataDir }

// Network returns the Bitcoin network of the node.
func (n *Node) Network() btccommon.Network { return btccommon.NetworkRegtest }

// Provider returns the bitcoin-infrastructure provider connected to the node.
func (n *Node) Provider() *provider.BitcoindClient { return n.provider }

// Call runs a node-level RPC method and decodes the result into out (nil to ignore it).
func (n *Node) Call(ctx context.Context, method string, out any, params ...any) error {
	return n.node.Client().Call(ctx, method, out, params...)
}

// WalletCall runs an RPC method on the funder wallet, which holds every mined coinbase.
func (n *Node) WalletCall(ctx context.Context, method string, out any, params ...any) error {
	return n.funder.Call(ctx, method, out, params...)
}

// BlockCount returns the height of the best block.
func (n *Node) BlockCount(ctx context.Context) (int64, error) {
	var height int64

	err := n.Call(ctx, "getblockcount", &height)

	return height, err
}

// Mine mines blocks paying the coinbase to the funder wallet and returns the block hashes.
func (n *Node) Mine(ctx context.Context, blocks int) ([]string, error) {
	return n.MineTo(ctx, n.minerAddr, blocks)
}

// MineTo mines blocks paying the coinbase to addr and returns the block hashes. It is the manual
// mining for tests that control blocks, and it works with the background miner running too.
func (n *Node) MineTo(ctx context.Context, addr string, blocks int) ([]string, error) {
	var hashes []string

	if err := n.Call(ctx, "generatetoaddress", &hashes, blocks, addr); err != nil {
		return nil, fmt.Errorf("generatetoaddress: %w", err)
	}

	if len(hashes) != blocks {
		return nil, fmt.Errorf("generatetoaddress mined %d blocks, want %d", len(hashes), blocks)
	}

	// wallets learn of new blocks asynchronously; wait, so that a wallet call right after sees
	// the block's transactions as confirmed
	if err := n.Call(ctx, "syncwithvalidationinterfacequeue", nil); err != nil {
		return nil, fmt.Errorf("syncwithvalidationinterfacequeue: %w", err)
	}

	return hashes, nil
}

// MineOnly mines one block with exactly the given mempool transactions, parents before children, and
// returns its hash. Anything else in the mempool stays there, also what arrives during the call. It
// fails, and mines nothing, when one of the transactions is no longer in the mempool.
func (n *Node) MineOnly(ctx context.Context, txids []string) (string, error) {
	if txids == nil {
		txids = []string{} // the node wants a list, not null
	}

	var block struct {
		Hash string `json:"hash"`
	}

	if err := n.Call(ctx, "generateblock", &block, n.minerAddr, txids); err != nil {
		return "", fmt.Errorf("generateblock: %w", err)
	}

	if err := n.Call(ctx, "syncwithvalidationinterfacequeue", nil); err != nil {
		return "", fmt.Errorf("syncwithvalidationinterfacequeue: %w", err)
	}

	return block.Hash, nil
}

// StartMiner starts the background miner goroutine that mines one block every interval. It does
// nothing when a miner already runs.
func (n *Node) StartMiner(interval time.Duration) {
	n.minerMu.Lock()
	defer n.minerMu.Unlock()

	if n.minerCancel != nil {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	n.minerCancel = cancel
	n.minerDone = done

	go func() {
		defer close(done)

		runMiner(ctx, interval, func(callCtx context.Context) error {
			_, err := n.MineTo(callCtx, n.minerAddr, 1)

			return err
		})
	}()
}

// runMiner calls mine every interval until ctx is cancelled. Each call gets its own timeout and
// does not see the cancellation of ctx, which is checked only between ticks: a block that is being
// mined is finished, so when runMiner returns no call is in flight and the height stays put.
func runMiner(ctx context.Context, interval time.Duration, mine func(context.Context) error) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			callCtx, callCancel := context.WithTimeout(context.Background(), minerCallTimeout)
			err := mine(callCtx)

			callCancel()

			if err != nil && ctx.Err() == nil {
				fmt.Printf("bitcoin miner: %v\n", err)
			}
		}
	}
}

// checkBitcoindVersion fails with a clear message when bitcoind is older than MinBitcoindVersion.
func checkBitcoindVersion(version int) error {
	if version < MinBitcoindVersion {
		return fmt.Errorf("bitcoind version %d is too old, the e2e tests need Bitcoin Core %d.%d or newer "+
			"(set %s to a newer bitcoind)",
			version, MinBitcoindVersion/10000, MinBitcoindVersion/100%100, EnvBitcoindBinary)
	}

	return nil
}

// StopMiner stops the background miner and waits for it to finish. It waits for a mining call that
// is in flight, at most minerCallTimeout (15 s). It is safe to call when no miner runs. Tests that
// need blocks to stay out (a stuck batch, a full mempool) stop the miner.
func (n *Node) StopMiner() {
	n.minerMu.Lock()
	cancel, done := n.minerCancel, n.minerDone
	n.minerCancel, n.minerDone = nil, nil
	n.minerMu.Unlock()

	if cancel == nil {
		return
	}

	cancel()
	<-done
}

// MinerRunning reports whether the background miner runs.
func (n *Node) MinerRunning() bool {
	n.minerMu.Lock()
	defer n.minerMu.Unlock()

	return n.minerCancel != nil
}

// Send pays sats to addr from the funder wallet without confirming it and returns the txid.
// feeRate is in sat/vB; zero lets the wallet choose.
func (n *Node) Send(ctx context.Context, addr string, sats int64, feeRate float64) (string, error) {
	if sats <= 0 {
		return "", errors.New("amount must be positive")
	}

	if err := n.ensureSpendable(ctx, sats); err != nil {
		return "", err
	}

	// sendtoaddress: address, amount, comment, comment_to, subtractfeefromamount, replaceable,
	// conf_target, estimate_mode, avoid_reuse, fee_rate
	params := []any{addr, json.Number(formatBTC(sats))}
	if feeRate > 0 {
		params = append(params, nil, nil, nil, nil, nil, nil, nil, feeRate)
	}

	var txid string
	if err := n.WalletCall(ctx, "sendtoaddress", &txid, params...); err != nil {
		return "", fmt.Errorf("sendtoaddress: %w", err)
	}

	return txid, nil
}

// Fund pays sats to addr from the funder wallet and mines until the payment is confirmed.
func (n *Node) Fund(ctx context.Context, addr string, sats int64) (string, error) {
	txid, err := n.Send(ctx, addr, sats, 0)
	if err != nil {
		return "", err
	}

	return txid, n.mineUntilConfirmed(ctx, txid)
}

// ConfirmTx mines blocks until the transaction is confirmed (at most maxConfirmBlocks blocks).
func (n *Node) ConfirmTx(ctx context.Context, txid string) error {
	return n.mineUntilConfirmed(ctx, txid)
}

// TxConfirmations returns the number of confirmations of a wallet or mempool transaction known
// to the node (0 for the mempool).
func (n *Node) TxConfirmations(ctx context.Context, txid string) (int64, error) {
	var tx struct {
		Confirmations int64 `json:"confirmations"`
	}

	if err := n.Call(ctx, "getrawtransaction", &tx, txid, true); err != nil {
		return 0, fmt.Errorf("getrawtransaction: %w", err)
	}

	return tx.Confirmations, nil
}

// Stop stops the background miner and bitcoind. Like StopMiner it waits for an in-flight mining
// call, at most minerCallTimeout. It is safe to call more than once; the data
// directory is removed with the test's temporary directory.
func (n *Node) Stop() error {
	n.stopOnce.Do(func() {
		n.StopMiner()

		if n.stopErr = n.node.Stop(); n.stopErr != nil {
			fmt.Printf("bitcoind has not stopped: %v, the end of its log:\n%s\n", n.stopErr, n.logTail())
		}
	})

	return n.stopErr
}

// logTail returns the last part of the log of bitcoind, which goes away with the data directory.
func (n *Node) logTail() string {
	const tailSize = 4_000

	content, err := os.ReadFile(filepath.Join(n.DataDir(), "regtest", "debug.log"))
	if err != nil {
		return err.Error()
	}

	return string(content[max(0, len(content)-tailSize):])
}

func (n *Node) mineUntilConfirmed(ctx context.Context, txid string) error {
	for range maxConfirmBlocks {
		if _, err := n.Mine(ctx, 1); err != nil {
			return err
		}

		confirmations, err := n.TxConfirmations(ctx, txid)
		if err != nil {
			return err
		}

		if confirmations > 0 {
			return nil
		}
	}

	return fmt.Errorf("transaction %s not confirmed after %d blocks", txid, maxConfirmBlocks)
}

// ensureSpendable mines to the funder until its balance covers sats plus a fee margin.
func (n *Node) ensureSpendable(ctx context.Context, sats int64) error {
	const feeMargin = 100_000

	for range 5 {
		var balance json.Number
		if err := n.WalletCall(ctx, "getbalance", &balance); err != nil {
			return fmt.Errorf("getbalance: %w", err)
		}

		have, err := regtest.ParseBTC(balance.String())
		if err != nil {
			return err
		}

		if have >= sats+feeMargin {
			return nil
		}

		if _, err := n.Mine(ctx, CoinbaseMaturityBlocks); err != nil {
			return err
		}
	}

	return fmt.Errorf("funder wallet cannot cover %d sats", sats)
}

func formatBTC(sats int64) string {
	return regtest.FormatBTC(sats)
}
