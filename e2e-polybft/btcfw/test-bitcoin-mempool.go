package btcfw

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
)

const (
	// DefaultHighFeeRate is the fee rate in sat/vB of the transactions FillMempool adds. It is far
	// above anything the bridge pays, so a batch built at a normal rate is outbid.
	DefaultHighFeeRate = 500.0

	// FillMempoolAmountSats is what each filler transaction pays to a fresh address.
	FillMempoolAmountSats = 20_000
)

// FillMempool adds count transactions that pay feeRate sat/vB (DefaultHighFeeRate when zero) to
// the mempool and returns their txids. The background miner is stopped first, because a block
// would confirm the transactions right away; start it again with StartMiner when the test wants
// the mempool to drain.
func (n *Node) FillMempool(ctx context.Context, count int, feeRate float64) ([]string, error) {
	if count <= 0 {
		return nil, errors.New("count must be positive")
	}

	if feeRate <= 0 {
		feeRate = DefaultHighFeeRate
	}

	n.StopMiner()

	// check the balance once, so that the loop does not mine blocks half-way through
	const feeMarginSats = 100_000

	if err := n.ensureSpendable(ctx, int64(count)*(FillMempoolAmountSats+feeMarginSats)); err != nil {
		return nil, err
	}

	txids := make([]string, 0, count)

	for i := range count {
		var addr string
		if err := n.WalletCall(ctx, "getnewaddress", &addr, "", "bech32m"); err != nil {
			return txids, fmt.Errorf("getnewaddress: %w", err)
		}

		txid, err := n.Send(ctx, addr, FillMempoolAmountSats, feeRate)
		if err != nil {
			return txids, fmt.Errorf("filler transaction %d: %w", i, err)
		}

		txids = append(txids, txid)
	}

	return txids, nil
}

// MempoolSize returns the number of transactions in the mempool.
func (n *Node) MempoolSize(ctx context.Context) (int, error) {
	var info struct {
		Size int `json:"size"`
	}

	if err := n.Call(ctx, "getmempoolinfo", &info); err != nil {
		return 0, fmt.Errorf("getmempoolinfo: %w", err)
	}

	return info.Size, nil
}

// Mempool returns the txids in the mempool, parents before their children.
func (n *Node) Mempool(ctx context.Context) ([]string, error) {
	var entries map[string]struct {
		AncestorCount int `json:"ancestorcount"`
	}

	if err := n.Call(ctx, "getrawmempool", &entries, true); err != nil {
		return nil, fmt.Errorf("getrawmempool: %w", err)
	}

	// a child has more ancestors than each of its parents
	return slices.SortedFunc(maps.Keys(entries), func(a, b string) int {
		return cmp.Or(cmp.Compare(entries[a].AncestorCount, entries[b].AncestorCount), cmp.Compare(a, b))
	}), nil
}
