package cardanofw

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/txbuilder"
)

// BitcoinBridgeSpend is a confirmed transaction that spends a coin of the bridging or the fee
// address: a batch, a cancel or a consolidation. Every amount is in satoshis.
type BitcoinBridgeSpend struct {
	TxID   string
	Height int64

	// BatchTags and CancelTags are the batch ids of its SKYB and SKYC tag outputs.
	BatchTags  []uint64
	CancelTags []uint64
	// DataOutputs counts its OP_RETURN outputs, the tags included.
	DataOutputs int

	InputSats  int64
	OutputSats int64
	AnchorSats int64

	// BridgeInputs counts its inputs from the bridging address.
	BridgeInputs  int
	BridgeInSats  int64
	BridgeOutSats int64
	FeeInSats     int64
	FeeOutSats    int64

	// PayoutSats are the values of its outputs to receivers: every output that is not a data
	// output, the anchor, or change to the bridging or the fee address.
	PayoutSats []int64
}

// NetworkFeeSats is what the transaction pays the miners: its inputs less its outputs.
func (s BitcoinBridgeSpend) NetworkFeeSats() int64 {
	return s.InputSats - s.OutputSats
}

// verboseBlock is the part of getblock verbosity 3 the scan reads.
type verboseBlock struct {
	Tx []struct {
		TxID string `json:"txid"`
		Vin  []struct {
			Coinbase string `json:"coinbase"`
			Prevout  *struct {
				Value        json.Number `json:"value"`
				ScriptPubKey struct {
					Hex string `json:"hex"`
				} `json:"scriptPubKey"`
			} `json:"prevout"`
		} `json:"vin"`
		Vout []struct {
			Value        json.Number `json:"value"`
			ScriptPubKey struct {
				Hex string `json:"hex"`
			} `json:"scriptPubKey"`
		} `json:"vout"`
	} `json:"tx"`
}

// BridgeSpends scans every block of the chain and returns, in block order, each transaction that
// spends a coin of the bridging or the fee address.
func (bc *TestBitcoinChain) BridgeSpends(ctx context.Context) ([]BitcoinBridgeSpend, error) {
	if bc.node == nil {
		return nil, errBitcoinNodeNotRunning
	}

	if bc.scripts == nil {
		return nil, errors.New("bitcoin bridge scripts are not derived yet")
	}

	bridgeScript, feeScript := bc.scripts.Bridge.PkScript(), bc.scripts.Fee.PkScript()

	tip, err := bc.node.BlockCount(ctx)
	if err != nil {
		return nil, err
	}

	var spends []BitcoinBridgeSpend

	for height := int64(1); height <= tip; height++ {
		var hash string
		if err := bc.node.Call(ctx, "getblockhash", &hash, height); err != nil {
			return nil, fmt.Errorf("block hash at %d: %w", height, err)
		}

		var block verboseBlock
		if err := bc.node.Call(ctx, "getblock", &block, hash, 3); err != nil {
			return nil, fmt.Errorf("block %s: %w", hash, err)
		}

		for _, tx := range block.Tx {
			spend := BitcoinBridgeSpend{TxID: tx.TxID, Height: height}
			isBridgeSpend := false

			for _, in := range tx.Vin {
				if in.Coinbase != "" || in.Prevout == nil {
					continue
				}

				script, value, err := scriptAndSats(in.Prevout.ScriptPubKey.Hex, in.Prevout.Value)
				if err != nil {
					return nil, fmt.Errorf("tx %s input: %w", tx.TxID, err)
				}

				spend.InputSats += value

				switch {
				case bytes.Equal(script, bridgeScript):
					spend.BridgeInputs++
					spend.BridgeInSats += value
					isBridgeSpend = true
				case bytes.Equal(script, feeScript):
					spend.FeeInSats += value
					isBridgeSpend = true
				}
			}

			if !isBridgeSpend {
				continue
			}

			for _, out := range tx.Vout {
				script, value, err := scriptAndSats(out.ScriptPubKey.Hex, out.Value)
				if err != nil {
					return nil, fmt.Errorf("tx %s output: %w", tx.TxID, err)
				}

				spend.OutputSats += value

				if id, ok := txbuilder.ParseBatchTag(script); ok {
					spend.BatchTags = append(spend.BatchTags, id)
				}

				if id, ok := txbuilder.ParseCancelTag(script); ok {
					spend.CancelTags = append(spend.CancelTags, id)
				}

				switch {
				case txbuilder.IsOpReturn(script):
					spend.DataOutputs++
				case txbuilder.IsAnchorScript(script):
					spend.AnchorSats += value
				case bytes.Equal(script, bridgeScript):
					spend.BridgeOutSats += value
				case bytes.Equal(script, feeScript):
					spend.FeeOutSats += value
				default:
					spend.PayoutSats = append(spend.PayoutSats, value)
				}
			}

			spends = append(spends, spend)
		}
	}

	return spends, nil
}

// scriptAndSats decodes a script and a BTC value of the node's JSON. A value has at most 8
// decimals, so rounding the float to satoshis is exact.
func scriptAndSats(scriptHex string, value json.Number) ([]byte, int64, error) {
	script, err := hex.DecodeString(scriptHex)
	if err != nil {
		return nil, 0, err
	}

	btc, err := value.Float64()
	if err != nil {
		return nil, 0, err
	}

	return script, int64(math.Round(btc * 1e8)), nil
}
