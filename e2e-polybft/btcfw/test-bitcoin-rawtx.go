package btcfw

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
)

// WalletAddressTypes maps the script classes the node wallet can sign for to its address types. It
// has no P2WSH address type.
var WalletAddressTypes = map[ScriptClass]string{
	ScriptClassP2PKH:  "legacy",
	ScriptClassP2SH:   "p2sh-segwit",
	ScriptClassP2WPKH: "bech32",
	ScriptClassP2TR:   "bech32m",
}

// WalletCoin is a confirmed coin of the node wallet on an address of its own.
type WalletCoin struct {
	Address string
	TxID    string
	Vout    uint32
	Sats    int64
}

// RawOutput pays sats to an address.
type RawOutput struct {
	Address string
	Sats    int64
}

// NewWalletCoin gives the node wallet a confirmed coin of sats on a new address of the class. The
// coin is locked, so that the wallet does not spend it for anything else; SendCoins still can.
func (n *Node) NewWalletCoin(ctx context.Context, class ScriptClass, sats int64) (WalletCoin, error) {
	addressType, ok := WalletAddressTypes[class]
	if !ok {
		return WalletCoin{}, fmt.Errorf("the node wallet has no %s addresses", class)
	}

	coin := WalletCoin{Sats: sats}
	if err := n.WalletCall(ctx, "getnewaddress", &coin.Address, "", addressType); err != nil {
		return WalletCoin{}, fmt.Errorf("getnewaddress %s: %w", addressType, err)
	}

	if _, err := n.Fund(ctx, coin.Address, sats); err != nil {
		return WalletCoin{}, err
	}

	utxos, err := n.provider.GetUtxos(ctx, coin.Address)
	if err != nil {
		return WalletCoin{}, err
	}

	if len(utxos) != 1 {
		return WalletCoin{}, fmt.Errorf("address %s has %d coins, want 1", coin.Address, len(utxos))
	}

	coin.TxID, coin.Vout = utxos[0].OutPoint.Hash.String(), utxos[0].OutPoint.Index

	return coin, n.WalletCall(ctx, "lockunspent", nil, false, []any{coin.input()})
}

func (c WalletCoin) input() map[string]any {
	return map[string]any{"txid": c.TxID, "vout": c.Vout}
}

// SendCoins broadcasts a transaction that spends the coins as its inputs, in the given order, and
// pays the outputs. There is no change: what the outputs leave is the network fee.
func (n *Node) SendCoins(ctx context.Context, coins []WalletCoin, outputs []RawOutput) (string, error) {
	inputs := make([]any, len(coins))
	for i, coin := range coins {
		inputs[i] = coin.input()
	}

	outs := make([]any, len(outputs))
	for i, out := range outputs {
		outs[i] = map[string]any{out.Address: json.Number(formatBTC(out.Sats))}
	}

	var raw string
	if err := n.Call(ctx, "createrawtransaction", &raw, inputs, outs); err != nil {
		return "", fmt.Errorf("createrawtransaction: %w", err)
	}

	var signed struct {
		Hex      string `json:"hex"`
		Complete bool   `json:"complete"`
	}

	if err := n.WalletCall(ctx, "signrawtransactionwithwallet", &signed, raw); err != nil {
		return "", fmt.Errorf("signrawtransactionwithwallet: %w", err)
	}

	if !signed.Complete {
		return "", errors.New("the node wallet cannot sign every input")
	}

	var txid string
	if err := n.Call(ctx, "sendrawtransaction", &txid, signed.Hex); err != nil {
		return "", fmt.Errorf("sendrawtransaction: %w", err)
	}

	return txid, nil
}
