package bitcointest

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"testing"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/provider"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/runes"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/txbuilder"
	bitcoinwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

// BridgedRune is the rune of the batches of NewRunes.
var BridgedRune = runes.RuneID{Block: 840_000, Tx: 3}

// NewRunes builds a mixed batch of n validators with the builder the batcher uses: one bitcoin receiver
// and runeReceivers receivers that get 100 of BridgedRune each. The bridging address has the runes in two
// UTXOs, with 50 more than the receivers get.
func NewRunes(tb testing.TB, n, runeReceivers int) *Fixture {
	tb.Helper()

	base := New(tb, n, 1, 1)

	utxo := func(label string, amount int64) provider.Utxo {
		return provider.Utxo{
			OutPoint: wire.OutPoint{Hash: chainhash.Hash(sha256.Sum256([]byte("runes-utxo/" + label)))},
			Value:    amount, Confirmed: true,
		}
	}
	receiver := func(label string) []byte {
		key := sha256.Sum256([]byte("runes-receiver/" + label))

		k, err := bitcoinwallet.NewKey(key[:])
		require.NoError(tb, err)

		return bitcoinwallet.P2TRPkScript(k.PublicKey())
	}

	runes1, runes2 := utxo("runes/1", txbuilder.RunePostage), utxo("runes/2", txbuilder.RunePostage)
	params := &txbuilder.RunesParams{
		ID: BridgedRune,
		Balances: map[wire.OutPoint]runes.Uint128{
			runes1.OutPoint: runes.NewUint128(60),
			runes2.OutPoint: runes.NewUint128(uint64(runeReceivers)*100 - 10),
		},
	}

	for i := range runeReceivers {
		params.Receivers = append(params.Receivers, txbuilder.RuneReceiver{
			PkScript: receiver(fmt.Sprint(i)), Amount: runes.NewUint128(100),
		})
	}

	batch, err := txbuilder.BuildBatch(txbuilder.BatchParams{
		BatchID: 7, Height: 880_000, SigningHeight: 880_002, BaseFeeRate: 2_000,
		Receivers:     []txbuilder.Receiver{{PkScript: receiver("bitcoin"), Amount: 60_000}},
		BridgingUtxos: []provider.Utxo{utxo("bitcoin", 1_000_000), runes1, runes2},
		FeeUtxos:      []provider.Utxo{utxo("fee", 10_000_000)},
		Bridge:        base.Batch.Bridge, Fee: base.Batch.Fee,
		Runes: params,
	})
	require.NoError(tb, err)
	require.NotNil(tb, batch.Runes)

	record, err := bitcoinwallet.EncodeBatch(batch)
	require.NoError(tb, err)

	return &Fixture{Batch: batch, Wallets: base.Wallets, Record: record}
}

// RunestoneIndex returns the output of the runestone.
func (f *Fixture) RunestoneIndex(tb testing.TB) int {
	tb.Helper()

	for i, out := range f.Batch.Tx.TxOut {
		if bytes.HasPrefix(out.PkScript, []byte{txscript.OP_RETURN, txscript.OP_13}) {
			return i
		}
	}

	require.Fail(tb, "the batch has no runestone")

	return -1
}

// WithTx replaces b in the record by tx, which has the inputs of b, and returns the record with the payment
// witness of validator i for it. Nothing is validated, unlike with EncodeBatch and CreateTxWitness: the
// signatures are good, whatever tx does with the runes.
func (f *Fixture) WithTx(tb testing.TB, tx *wire.MsgTx, i int) (record, payment []byte) {
	tb.Helper()

	var before, after bytes.Buffer

	require.NoError(tb, f.Batch.Tx.SerializeNoWitness(&before))
	require.NoError(tb, tx.SerializeNoWitness(&after))
	require.True(tb, bytes.HasPrefix(f.Record[1:], before.Bytes()))

	record = append(append([]byte{f.Record[0]}, after.Bytes()...), f.Record[1+before.Len():]...)

	prevouts := make([]*wire.TxOut, len(tx.TxIn))

	for j, group := range f.Batch.Groups {
		script := f.Batch.Bridge
		if group == bitcoinwallet.GroupFee {
			script = f.Batch.Fee
		}

		prevouts[j] = wire.NewTxOut(f.Batch.Amounts[j], script.PkScript())
	}

	hasher, err := bitcoinwallet.NewSigHasher(tx, prevouts)
	require.NoError(tb, err)

	witness := &bitcoinwallet.BitcoinKeyWitness{PubKey: f.PaymentKey(i)}

	for j, group := range f.Batch.Groups {
		if group != bitcoinwallet.GroupBridging {
			continue
		}

		sig, err := hasher.Sign(f.Wallets[i].MultiSig, j, f.Batch.Bridge)
		require.NoError(tb, err)

		entry := bitcoinwallet.InputSignature{InputIndex: uint16(j)}
		copy(entry.Signature[:], sig)

		witness.Signatures = append(witness.Signatures, entry)
	}

	payment, err = witness.Encode()
	require.NoError(tb, err)

	return record, payment
}
