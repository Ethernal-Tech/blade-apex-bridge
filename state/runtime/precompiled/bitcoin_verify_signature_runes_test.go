package precompiled

import (
	"bytes"
	"testing"

	"github.com/0xPolygon/polygon-edge/state/runtime/precompiled/bitcointest"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/runes"
	bitcoinwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

func Test_bitcoinVerifySignaturePrecompile_Runes(t *testing.T) {
	f := bitcointest.NewRunes(t, 4, 2)
	require.EqualValues(t, bitcoinwallet.BatchRecordVersionRunes, f.Record[0])

	for i := range f.Wallets {
		payment, fee := f.Witnesses(t, i)

		require.Equal(t, abiBoolTrue, runBitcoin(t, encodeBitcoinVerifySignature(t, f.Record, payment, f.PaymentKey(i), true)))
		require.Equal(t, abiBoolTrue, runBitcoin(t, encodeBitcoinVerifySignature(t, f.Record, fee, f.FeeKey(i), true)))
	}
}

// AD-1275: every signature here is good, so the answer false comes from the check of the runes.
func Test_bitcoinVerifySignaturePrecompile_RunesRefused(t *testing.T) {
	f := bitcointest.NewRunes(t, 4, 2)
	stoneIndex := f.RunestoneIndex(t)

	stone, cenotaph := runes.Decipher(f.Batch.Tx)
	require.Nil(t, cenotaph)
	require.Len(t, stone.Edicts, 2)

	outputWith := func(script []byte, except uint32) uint32 {
		for i, out := range f.Batch.Tx.TxOut {
			if bytes.Equal(out.PkScript, script) && uint32(i) != except {
				return uint32(i)
			}
		}

		require.Fail(t, "no such output")

		return 0
	}

	none := uint32(len(f.Batch.Tx.TxOut))
	change := outputWith(f.Batch.Bridge.PkScript(), *stone.Pointer)
	feeChange := outputWith(f.Batch.Fee.PkScript(), none)
	anchor := outputWith([]byte{txscript.OP_1, txscript.OP_DATA_2, 0x4e, 0x73}, none)
	tag := none - 1
	require.Equal(t, byte(txscript.OP_RETURN), f.Batch.Tx.TxOut[tag].PkScript[0])

	answer := func(t *testing.T, tx *wire.MsgTx) []byte {
		t.Helper()

		record, payment := f.WithTx(t, tx, 1)

		return runBitcoin(t, encodeBitcoinVerifySignature(t, record, payment, f.PaymentKey(1), true))
	}

	rewritten := func(t *testing.T, change func(*runes.Runestone)) *wire.MsgTx {
		t.Helper()

		s := &runes.Runestone{Edicts: append([]runes.Edict{}, stone.Edicts...), Pointer: stone.Pointer}
		change(s)

		script, err := s.Script()
		require.NoError(t, err)

		tx := f.Batch.Tx.Copy()
		tx.TxOut[stoneIndex].PkScript = script

		return tx
	}

	t.Run("control: the unchanged runestone", func(t *testing.T) {
		require.Equal(t, abiBoolTrue, answer(t, rewritten(t, func(*runes.Runestone) {})))
	})

	edictTo := func(output uint32) func(*runes.Runestone) {
		return func(s *runes.Runestone) { s.Edicts[1].Output = output }
	}
	pointerTo := func(output uint32) func(*runes.Runestone) {
		return func(s *runes.Runestone) { s.Pointer = &output }
	}

	for name, change := range map[string]func(*runes.Runestone){
		"edict for all outputs":    edictTo(none),
		"edict for an OP_RETURN":   edictTo(tag),
		"edict for the anchor":     edictTo(anchor),
		"edict for the fee change": edictTo(feeChange),
		"edict for the BTC change": edictTo(change),
		"two edicts, one output":   edictTo(stone.Edicts[0].Output),
		"pointer to an OP_RETURN":  pointerTo(tag),
		"pointer to a receiver":    pointerTo(stone.Edicts[0].Output),
		"pointer to the fee":       pointerTo(feeChange),
		"no pointer":               func(s *runes.Runestone) { s.Pointer = nil },
		"receiver gets too little": func(s *runes.Runestone) { s.Edicts[1].Amount = runes.NewUint128(1_000) },
		"another rune":             func(s *runes.Runestone) { s.Edicts[1].ID.Tx++ },
		"mint":                     func(s *runes.Runestone) { s.Mint = &bitcointest.BridgedRune },
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, abiBoolFalse, answer(t, rewritten(t, change)))
		})
	}

	for name, script := range map[string][]byte{
		"cenotaph":     {txscript.OP_RETURN, txscript.OP_13, txscript.OP_1},
		"no runestone": {txscript.OP_RETURN},
	} {
		t.Run(name, func(t *testing.T) {
			tx := f.Batch.Tx.Copy()
			tx.TxOut[stoneIndex].PkScript = script

			require.Equal(t, abiBoolFalse, answer(t, tx))
		})
	}

	// the signatures do not cover the balances in the record
	payment, _ := f.Witnesses(t, 1)

	t.Run("runestone without runes at the inputs", func(t *testing.T) {
		var tx bytes.Buffer

		require.NoError(t, f.Batch.Tx.SerializeNoWitness(&tx))

		// version, b, amounts and groups; then the rune id (12), the count (1) and two entries of 17 bytes
		start := 1 + tx.Len() + 9*len(f.Batch.Tx.TxIn)
		record := append(append([]byte{}, f.Record[:start]...), f.Record[start+12+1+2*17:]...)
		record[0] = bitcoinwallet.BatchRecordVersion

		_, err := bitcoinwallet.DecodeBatch(record)
		require.ErrorContains(t, err, "without runes at the inputs")

		require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, record, payment, f.PaymentKey(1), true)))
	})

	t.Run("cancel_b with a runestone", func(t *testing.T) {
		var before, after bytes.Buffer

		require.NoError(t, f.Batch.Cancel.SerializeNoWitness(&before))

		cancel := f.Batch.Cancel.Copy()
		cancel.AddTxOut(wire.NewTxOut(0, []byte{txscript.OP_RETURN, txscript.OP_13}))
		require.NoError(t, cancel.SerializeNoWitness(&after))

		record := append(bytes.TrimSuffix(bytes.Clone(f.Record), before.Bytes()), after.Bytes()...)

		_, err := bitcoinwallet.DecodeBatch(record)
		require.ErrorContains(t, err, "cancel_b has a runestone")

		// the payment witness does not sign cancel_b
		require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, record, payment, f.PaymentKey(1), true)))
	})
}
