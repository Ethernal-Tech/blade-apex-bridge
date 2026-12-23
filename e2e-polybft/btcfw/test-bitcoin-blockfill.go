package btcfw

import (
	"context"
	"errors"
	"fmt"
	"math"

	btccommon "github.com/Ethernal-Tech/bitcoin-infrastructure/common"
)

const (
	blockFillerOutputs     = 230
	blockFillerOutputSats  = 1_000
	blockFillerFeeSats     = 5_000_000 // the most a filler can pay
	blockReservedWeight    = 8_000
	blockFillerMaxWeight   = 40_000
	blockFillerMinWeight   = 39_000
	witnessScaleFactor     = 4
	blockFillerCoinSats    = blockFillerOutputs*blockFillerOutputSats + blockFillerFeeSats
	blockFillerChangeFloor = 1_000
)

// SmallBlocksArgs are the bitcoind arguments that make its blocks so small that one transaction of
// FillBlocks fills a block: what is left has no room for a batch.
func SmallBlocksArgs() []string {
	return []string{
		fmt.Sprintf("-blockreservedweight=%d", blockReservedWeight),
		fmt.Sprintf("-blockmaxweight=%d", blockReservedWeight+blockFillerMaxWeight),
	}
}

// NewBlockFillers prepares the coins for count transactions of FillBlocks. It mines blocks, so it is
// called before the test stops the miner.
func (n *Node) NewBlockFillers(ctx context.Context, count int) ([]WalletCoin, error) {
	coins := make([]WalletCoin, 0, count)

	for range count {
		coin, err := n.NewWalletCoin(ctx, ScriptClassP2WPKH, blockFillerCoinSats)
		if err != nil {
			return nil, err
		}

		coins = append(coins, coin)
	}

	return coins, nil
}

// FillBlocks sends a transaction for each coin that pays feeRate sat/vB and fills a block of a node
// started with SmallBlocksArgs. So for as many blocks as there are coins, the node mines only
// transactions that pay more than feeRate.
func (n *Node) FillBlocks(ctx context.Context, coins []WalletCoin, feeRate float64) ([]string, error) {
	fee := int64(math.Ceil(feeRate * blockFillerMaxWeight / witnessScaleFactor))
	if fee > blockFillerFeeSats-blockFillerChangeFloor {
		return nil, fmt.Errorf("a filler cannot pay %d sat", fee)
	}

	txids := make([]string, 0, len(coins))

	for _, coin := range coins {
		outputs := make([]RawOutput, blockFillerOutputs)

		for i := range outputs {
			addr, err := NewReceiveAddress(ScriptClassP2TR, btccommon.NetworkRegtest)
			if err != nil {
				return nil, err
			}

			outputs[i] = RawOutput{Address: addr, Sats: blockFillerOutputSats}
		}

		outputs[0].Sats += blockFillerFeeSats - fee // the change

		txid, err := n.SendCoins(ctx, []WalletCoin{coin}, outputs)
		if err != nil {
			return nil, fmt.Errorf("block filler: %w", err)
		}

		txids = append(txids, txid)

		var entry struct {
			Weight int `json:"weight"`
		}

		if err := n.Call(ctx, "getmempoolentry", &entry, txid); err != nil {
			return nil, fmt.Errorf("getmempoolentry: %w", err)
		}

		if entry.Weight > blockFillerMaxWeight || entry.Weight < blockFillerMinWeight {
			return nil, errors.New("a filler does not fill a block, its weight is " + fmt.Sprint(entry.Weight))
		}
	}

	return txids, nil
}
