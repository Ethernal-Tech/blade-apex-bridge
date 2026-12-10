// Package bitcointest builds Bitcoin batch records and witnesses with the bitcoin-infrastructure
// wallet API, for the tests of the Bitcoin signature verification precompile.
package bitcointest

import (
	"crypto/sha256"
	"fmt"
	"testing"

	bitcoinwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
	"github.com/stretchr/testify/require"
)

// Fixture is a batch of n validators with the wallets that signed it.
type Fixture struct {
	Batch   *bitcoinwallet.Batch
	Wallets []*bitcoinwallet.Wallet
	Record  []byte
}

// New builds a batch of n validators with bridgeIn bridging inputs and feeIn fee
// inputs (interleaved) and a cancel_b spending the fee inputs. Keys are deterministic.
func New(tb testing.TB, n, bridgeIn, feeIn int) *Fixture {
	tb.Helper()

	wallets := make([]*bitcoinwallet.Wallet, n)
	payment := make([]bitcoinwallet.XOnlyPubKey, n)
	fee := make([]bitcoinwallet.XOnlyPubKey, n)

	for i := range wallets {
		m := sha256.Sum256([]byte(fmt.Sprintf("precompile-test/%d/%d/payment", n, i)))
		f := sha256.Sum256([]byte(fmt.Sprintf("precompile-test/%d/%d/fee", n, i)))

		w, err := bitcoinwallet.NewWallet(m[:], f[:])
		require.NoError(tb, err)

		wallets[i], payment[i], fee[i] = w, w.MultiSig.PublicKey(), w.Fee.PublicKey()
	}

	bridgeScript, err := bitcoinwallet.NewBridgeMultiATaprootScript(payment)
	require.NoError(tb, err)

	feeScript, err := bitcoinwallet.NewBridgeMultiATaprootScript(fee)
	require.NoError(tb, err)

	batch := &bitcoinwallet.Batch{Tx: wire.NewMsgTx(bitcoinwallet.BatchTxVersion), Bridge: bridgeScript, Fee: feeScript}

	for bi, fi := 0, 0; bi < bridgeIn || fi < feeIn; {
		group := bitcoinwallet.GroupBridging
		if bi >= bridgeIn || (fi < feeIn && (bi+fi)%2 == 1) {
			group = bitcoinwallet.GroupFee
		}

		var label string

		if group == bitcoinwallet.GroupFee {
			label, fi = fmt.Sprintf("fee/%d", fi), fi+1
		} else {
			label, bi = fmt.Sprintf("bridge/%d", bi), bi+1
		}

		hash := chainhash.Hash(sha256.Sum256([]byte("utxo/" + label)))
		in := wire.NewTxIn(wire.NewOutPoint(&hash, uint32(len(batch.Tx.TxIn))), nil, nil)
		in.Sequence = 0xfffffffd

		batch.Tx.AddTxIn(in)
		batch.Amounts = append(batch.Amounts, 100_000+int64(len(batch.Amounts))*1_000)
		batch.Groups = append(batch.Groups, group)
	}

	batch.Tx.AddTxOut(wire.NewTxOut(50_000, bitcoinwallet.P2TRPkScript(bridgeScript.OutputKey())))
	batch.Tx.AddTxOut(wire.NewTxOut(0, []byte{txscript.OP_RETURN, 0x02, 'h', 'i'}))
	batch.Tx.LockTime = 880_000

	batch.Cancel = wire.NewMsgTx(bitcoinwallet.BatchTxVersion)

	for i, g := range batch.Groups {
		if g != bitcoinwallet.GroupFee {
			continue
		}

		in := wire.NewTxIn(&batch.Tx.TxIn[i].PreviousOutPoint, nil, nil)
		in.Sequence = 0xfffffffd

		batch.Cancel.AddTxIn(in)
	}

	batch.Cancel.AddTxOut(wire.NewTxOut(40_000, bitcoinwallet.P2TRPkScript(feeScript.OutputKey())))
	batch.Cancel.LockTime = 880_006

	record, err := bitcoinwallet.EncodeBatch(batch)
	require.NoError(tb, err)

	return &Fixture{Batch: batch, Wallets: wallets, Record: record}
}

// witnesses returns the encoded payment and fee witness of validator i.
func (f *Fixture) Witnesses(tb testing.TB, i int) (payment, fee []byte) {
	tb.Helper()

	p, fw, err := bitcoinwallet.CreateTxWitness(f.Batch, f.Wallets[i])
	require.NoError(tb, err)

	payment, err = p.Encode()
	require.NoError(tb, err)

	fee, err = fw.Encode()
	require.NoError(tb, err)

	return payment, fee
}

func (f *Fixture) PaymentKey(i int) [32]byte { return f.Wallets[i].MultiSig.PublicKey() }
func (f *Fixture) FeeKey(i int) [32]byte     { return f.Wallets[i].Fee.PublicKey() }

// NewMaxRecord builds the largest batch record DecodeBatch accepts, with n validators
// (the largest scripts), one bridging input and one fee input (so a payment witness has a single
// signature). With manyOutputs the room of b and cancel_b is filled with small outputs, otherwise
// with one output with a large OP_RETURN script.
func NewMaxRecord(tb testing.TB, n int, manyOutputs bool) *Fixture {
	tb.Helper()

	f := New(tb, n, 1, 1)

	fill := func(tx *wire.MsgTx) {
		valid := func() bool {
			_, err := bitcoinwallet.EncodeBatch(f.Batch)

			return err == nil
		}

		if manyOutputs {
			for {
				tx.AddTxOut(wire.NewTxOut(1, bitcoinwallet.P2TRPkScript(f.Batch.Bridge.OutputKey())))

				if !valid() {
					tx.TxOut = tx.TxOut[:len(tx.TxOut)-1]

					return
				}
			}
		}

		tx.AddTxOut(wire.NewTxOut(0, []byte{txscript.OP_RETURN}))

		last := len(tx.TxOut) - 1
		lo, hi := 1, 20_000

		for lo < hi {
			mid := (lo + hi + 1) / 2
			tx.TxOut[last].PkScript = make([]byte, mid)

			if valid() {
				lo = mid
			} else {
				hi = mid - 1
			}
		}

		tx.TxOut[last].PkScript = make([]byte, lo)
	}

	fill(f.Batch.Tx)
	fill(f.Batch.Cancel)

	record, err := bitcoinwallet.EncodeBatch(f.Batch)
	require.NoError(tb, err)

	f.Record = record

	return f
}
