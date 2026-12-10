package precompiled

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"testing"

	"github.com/0xPolygon/polygon-edge/chain"
	"github.com/0xPolygon/polygon-edge/contracts"
	"github.com/0xPolygon/polygon-edge/helper/hex"
	"github.com/0xPolygon/polygon-edge/state/runtime"
	"github.com/0xPolygon/polygon-edge/state/runtime/precompiled/bitcointest"
	"github.com/0xPolygon/polygon-edge/types"
	bitcoinwallet "github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/Ethernal-Tech/ethgo/abi"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/chainhash/v2"
	"github.com/stretchr/testify/require"
)

var bitcoinVerifyInputABIType = abi.MustNewType("tuple(bytes, bytes, bytes32, bool)")

func encodeBitcoinVerifySignature(tb testing.TB, data, signature []byte, key [32]byte, isTx bool) []byte {
	tb.Helper()

	encoded, err := bitcoinVerifyInputABIType.Encode(map[string]interface{}{
		"0": data, "1": signature, "2": key, "3": isTx,
	})
	require.NoError(tb, err)

	return encoded
}

func runBitcoin(t *testing.T, input []byte) []byte {
	t.Helper()

	out, err := (&bitcoinVerifySignaturePrecompile{}).run(input, types.ZeroAddress, nil)
	require.NoError(t, err)

	return out
}

// mutateWitness decodes a witness, applies f to it and encodes it again without the entry checks.
func mutateWitness(t *testing.T, witness []byte, f func(w *bitcoinwallet.BitcoinKeyWitness)) []byte {
	t.Helper()

	w, err := bitcoinwallet.DecodeBitcoinKeyWitness(witness)
	require.NoError(t, err)

	f(w)

	return rawWitness(w.PubKey, w.Signatures)
}

func rawWitness(key bitcoinwallet.XOnlyPubKey, sigs []bitcoinwallet.InputSignature) []byte {
	out := append([]byte{}, key[:]...)
	out = append(out, byte(len(sigs))) // counts used in tests are below 0xfd

	for _, s := range sigs {
		out = binary.LittleEndian.AppendUint16(out, s.InputIndex)
		out = append(out, s.Signature[:]...)
	}

	return out
}

func Test_bitcoinVerifySignaturePrecompile_PoP(t *testing.T) {
	keyPriv := sha256.Sum256([]byte("precompile-test/pop-key"))

	key, err := bitcoinwallet.NewKey(keyPriv[:])
	require.NoError(t, err)

	other, err := bitcoinwallet.GenerateKey()
	require.NoError(t, err)

	// Registration.sol passes the 32-byte registration message hash
	msgHash := sha256.Sum256([]byte("registration of validator 1"))
	msg := msgHash[:]

	sig, err := key.SignPoP(msg)
	require.NoError(t, err)

	t.Run("valid", func(t *testing.T) {
		require.Equal(t, abiBoolTrue, runBitcoin(t, encodeBitcoinVerifySignature(t, msg, sig, key.PublicKey(), false)))
	})

	// AD-1267: a proof of possession is 30,000 gas, so its size is fixed before any hashing
	t.Run("message that is not 32 bytes is false even with a valid signature over it", func(t *testing.T) {
		for _, size := range []int{0, 1, 31, 33, 64, 1 << 20} {
			m := make([]byte, size)
			s, err := key.SignPoP(m)
			require.NoError(t, err)

			require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, m, s, key.PublicKey(), false)), "size %d", size)
		}
	})

	t.Run("AD-1267: the signature check is not reached for a message that is not 32 bytes", func(t *testing.T) {
		var calls int

		orig := bitcoinVerifyPoP
		bitcoinVerifyPoP = func(k bitcoinwallet.XOnlyPubKey, m, s []byte) error {
			calls++

			return orig(k, m, s)
		}

		t.Cleanup(func() { bitcoinVerifyPoP = orig })

		for _, size := range []int{0, 31, 33, 1 << 20} {
			input := encodeBitcoinVerifySignature(t, make([]byte, size), sig, key.PublicKey(), false)
			require.Equal(t, abiBoolFalse, runBitcoin(t, input), "size %d", size)
		}

		// a signature that is not 64 bytes does not reach it either
		require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, msg, sig[:63], key.PublicKey(), false)))
		require.Equal(t, 0, calls)

		require.Equal(t, abiBoolTrue, runBitcoin(t, encodeBitcoinVerifySignature(t, msg, sig, key.PublicKey(), false)))
		require.Equal(t, 1, calls)
	})

	t.Run("wrong tag", func(t *testing.T) {
		// BIP340 signature over a hash with another tag, and over the untagged sha256
		for _, hash := range [][32]byte{
			*chainhash.TaggedHash([]byte("Skyline/BTC/Other"), msg),
			sha256.Sum256(msg),
		} {
			s := signHash(t, keyPriv[:], hash)

			require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, msg, s, key.PublicKey(), false)))
		}
	})

	t.Run("pop hash is the documented tag", func(t *testing.T) {
		require.Equal(t, [32]byte(*chainhash.TaggedHash([]byte("Skyline/BTC/PoP"), msg)), bitcoinwallet.PoPHash(msg))
		require.Equal(t, "Skyline/BTC/PoP", bitcoinwallet.PoPTag)
	})

	t.Run("wrong key", func(t *testing.T) {
		require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, msg, sig, other.PublicKey(), false)))
	})

	t.Run("wrong message", func(t *testing.T) {
		require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, make([]byte, 32), sig, key.PublicKey(), false)))
	})

	t.Run("key that is not on the curve", func(t *testing.T) {
		var bad [32]byte

		for i := range bad {
			bad[i] = 0xff
		}

		require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, msg, sig, bad, false)))
	})

	t.Run("truncated and oversized signature", func(t *testing.T) {
		for _, s := range [][]byte{nil, sig[:63], append(append([]byte{}, sig...), 0), make([]byte, 64)} {
			require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, msg, s, key.PublicKey(), false)))
		}
	})

	t.Run("witness is not a pop", func(t *testing.T) {
		f := bitcointest.New(t, 4, 2, 1)
		payment, _ := f.Witnesses(t, 0)

		require.Equal(t, abiBoolFalse, runBitcoin(t, encodeBitcoinVerifySignature(t, f.Record, payment, f.PaymentKey(0), false)))
	})
}

// signHash makes a BIP340 signature over an arbitrary 32-byte digest; the wallet key type signs
// only PoP and sighash digests.
func signHash(t *testing.T, priv []byte, hash [32]byte) []byte {
	t.Helper()

	key, _ := btcec.PrivKeyFromBytes(priv)

	sig, err := schnorr.Sign(key, hash[:])
	require.NoError(t, err)

	return sig.Serialize()
}

func Test_bitcoinVerifySignaturePrecompile_BatchWitness(t *testing.T) {
	// 4 validators, 3 bridging and 2 fee inputs of b, cancel_b spends the 2 fee inputs
	f := bitcointest.New(t, 4, 3, 2)
	payment, fee := f.Witnesses(t, 1)
	inB := len(f.Batch.Tx.TxIn)

	check := func(t *testing.T, record, witness []byte, key [32]byte, want []byte) {
		t.Helper()

		require.Equal(t, want, runBitcoin(t, encodeBitcoinVerifySignature(t, record, witness, key, true)))
	}

	t.Run("payment witness", func(t *testing.T) {
		w, err := bitcoinwallet.DecodeBitcoinKeyWitness(payment)
		require.NoError(t, err)
		require.Len(t, w.Signatures, 3) // the bridging inputs of b only

		check(t, f.Record, payment, f.PaymentKey(1), abiBoolTrue)
	})

	t.Run("fee witness covers the fee inputs of b and every input of cancel_b", func(t *testing.T) {
		w, err := bitcoinwallet.DecodeBitcoinKeyWitness(fee)
		require.NoError(t, err)
		require.Len(t, w.Signatures, 4)

		indexes := make([]int, 0, len(w.Signatures))
		for _, s := range w.Signatures {
			indexes = append(indexes, int(s.InputIndex))
		}

		require.Equal(t, []int{1, 3, inB, inB + 1}, indexes)

		check(t, f.Record, fee, f.FeeKey(1), abiBoolTrue)
	})

	t.Run("every validator, both witnesses", func(t *testing.T) {
		for i := range f.Wallets {
			p, fw := f.Witnesses(t, i)

			check(t, f.Record, p, f.PaymentKey(i), abiBoolTrue)
			check(t, f.Record, fw, f.FeeKey(i), abiBoolTrue)
		}
	})

	t.Run("batch without cancel_b", func(t *testing.T) {
		nf := bitcointest.New(t, 4, 2, 1)
		nf.Batch.Cancel = nil

		record, err := bitcoinwallet.EncodeBatch(nf.Batch)
		require.NoError(t, err)

		nf.Record = record

		p, fw := nf.Witnesses(t, 0)

		check(t, record, p, nf.PaymentKey(0), abiBoolTrue)
		check(t, record, fw, nf.FeeKey(0), abiBoolTrue)
	})

	t.Run("wrong key argument", func(t *testing.T) {
		check(t, f.Record, payment, f.PaymentKey(2), abiBoolFalse)
		check(t, f.Record, payment, f.FeeKey(1), abiBoolFalse)
		check(t, f.Record, payment, [32]byte{}, abiBoolFalse)
	})

	t.Run("embedded key differs from the argument", func(t *testing.T) {
		// signatures of validator 1, header of validator 2
		forged := mutateWitness(t, payment, func(w *bitcoinwallet.BitcoinKeyWitness) { w.PubKey = f.Wallets[2].MultiSig.PublicKey() })

		check(t, f.Record, forged, f.PaymentKey(1), abiBoolFalse)
		check(t, f.Record, forged, f.PaymentKey(2), abiBoolFalse) // and the signatures are not valid for it
	})

	t.Run("key that is in no script", func(t *testing.T) {
		stranger, err := bitcoinwallet.GenerateKey()
		require.NoError(t, err)

		forged := mutateWitness(t, payment, func(w *bitcoinwallet.BitcoinKeyWitness) { w.PubKey = stranger.PublicKey() })

		check(t, f.Record, forged, stranger.PublicKey(), abiBoolFalse)
	})

	t.Run("payment witness given for the fee key and the other way round", func(t *testing.T) {
		check(t, f.Record, fee, f.PaymentKey(1), abiBoolFalse)
		check(t, f.Record, payment, f.FeeKey(1), abiBoolFalse)
	})

	t.Run("missing signature for one input", func(t *testing.T) {
		for _, w := range [][]byte{payment, fee} {
			for drop := range (len(w) - 33) / 66 {
				short := mutateWitness(t, w, func(w *bitcoinwallet.BitcoinKeyWitness) {
					w.Signatures = append(append([]bitcoinwallet.InputSignature{}, w.Signatures[:drop]...), w.Signatures[drop+1:]...)
				})

				key := f.PaymentKey(1)
				if len(w) == len(fee) {
					key = f.FeeKey(1)
				}

				check(t, f.Record, short, key, abiBoolFalse)
			}
		}
	})

	t.Run("extra signature for a foreign input", func(t *testing.T) {
		// the payment key also signs input 1, which belongs to the fee group
		extra := mutateWitness(t, payment, func(w *bitcoinwallet.BitcoinKeyWitness) {
			w.Signatures = append(w.Signatures, bitcoinwallet.InputSignature{InputIndex: 1, Signature: w.Signatures[0].Signature})
		})

		check(t, f.Record, extra, f.PaymentKey(1), abiBoolFalse)

		// the fee key signs one more cancel_b input than exists
		extraFee := mutateWitness(t, fee, func(w *bitcoinwallet.BitcoinKeyWitness) {
			w.Signatures = append(w.Signatures, bitcoinwallet.InputSignature{InputIndex: uint16(inB + 2), Signature: w.Signatures[0].Signature})
		})

		check(t, f.Record, extraFee, f.FeeKey(1), abiBoolFalse)
	})

	t.Run("duplicate index", func(t *testing.T) {
		dup := mutateWitness(t, payment, func(w *bitcoinwallet.BitcoinKeyWitness) {
			w.Signatures[1] = w.Signatures[0]
		})

		check(t, f.Record, dup, f.PaymentKey(1), abiBoolFalse)

		// the same count with the duplicate in place of the last input
		dupLast := mutateWitness(t, payment, func(w *bitcoinwallet.BitcoinKeyWitness) {
			w.Signatures[len(w.Signatures)-1].InputIndex = w.Signatures[0].InputIndex
		})

		check(t, f.Record, dupLast, f.PaymentKey(1), abiBoolFalse)
	})

	t.Run("signature moved to another input", func(t *testing.T) {
		swapped := mutateWitness(t, payment, func(w *bitcoinwallet.BitcoinKeyWitness) {
			w.Signatures[0].Signature, w.Signatures[1].Signature = w.Signatures[1].Signature, w.Signatures[0].Signature
		})

		check(t, f.Record, swapped, f.PaymentKey(1), abiBoolFalse)
	})

	t.Run("corrupted signature", func(t *testing.T) {
		bad := mutateWitness(t, payment, func(w *bitcoinwallet.BitcoinKeyWitness) { w.Signatures[2].Signature[10] ^= 1 })

		check(t, f.Record, bad, f.PaymentKey(1), abiBoolFalse)
	})

	t.Run("witness for another record", func(t *testing.T) {
		other := bitcointest.New(t, 4, 3, 2)
		other.Batch.Tx.LockTime++

		record, err := bitcoinwallet.EncodeBatch(other.Batch)
		require.NoError(t, err)

		check(t, record, payment, f.PaymentKey(1), abiBoolFalse)
	})

	t.Run("truncated and oversized witness", func(t *testing.T) {
		for _, w := range [][]byte{
			nil, payment[:1], payment[:32], payment[:33], payment[:len(payment)-1],
			append(append([]byte{}, payment...), 0),
			append(append([]byte{}, payment...), make([]byte, 66)...),
		} {
			check(t, f.Record, w, f.PaymentKey(1), abiBoolFalse)
		}
	})

	t.Run("count above the cap", func(t *testing.T) {
		for _, count := range []int{81, 0xfc} {
			w := append([]byte{}, keyBytes(f.PaymentKey(1))...)
			w = append(w, byte(count))
			w = append(w, make([]byte, 66*count)...)

			check(t, f.Record, w, f.PaymentKey(1), abiBoolFalse)
		}

		// CompactSize with a marker byte
		w := append([]byte{}, keyBytes(f.PaymentKey(1))...)
		w = append(w, 0xfd, 0x51, 0x00)
		w = append(w, make([]byte, 66*81)...)

		check(t, f.Record, w, f.PaymentKey(1), abiBoolFalse)
	})

	t.Run("count zero", func(t *testing.T) {
		check(t, f.Record, append(append([]byte{}, keyBytes(f.PaymentKey(1))...), 0), f.PaymentKey(1), abiBoolFalse)
	})

	t.Run("malformed records", func(t *testing.T) {
		wrongVersion := append([]byte{}, f.Record...)
		wrongVersion[0] = 2

		for _, r := range [][]byte{
			nil, {0x01}, f.Record[:len(f.Record)-1], append(append([]byte{}, f.Record...), 0), wrongVersion,
		} {
			check(t, r, payment, f.PaymentKey(1), abiBoolFalse)
		}
	})
}

func Test_bitcoinVerifySignaturePrecompile_InvalidInput(t *testing.T) {
	prec := &bitcoinVerifySignaturePrecompile{}
	valid := encodeBitcoinVerifySignature(t, []byte("data"), make([]byte, 64), [32]byte{1}, false)
	validPadded := encodeBitcoinVerifySignature(t, []byte("data"), make([]byte, 33), [32]byte{1}, false)

	// the unmodified inputs are fine: only the padding makes the inputs below invalid
	for _, in := range [][]byte{valid, validPadded} {
		_, err := prec.run(in, types.ZeroAddress, nil)
		require.NoError(t, err)
	}

	inputs := map[string][]byte{
		"nil":               nil,
		"short":             valid[:100],
		"head only":         valid[:128],
		"truncated":         valid[:len(valid)-1],
		"trailing byte":     append(append([]byte{}, valid...), 0),
		"bool is 2":         withWord(valid, 3, 2),
		"data offset":       withWord(valid, 0, 160),
		"signature offset":  withWord(valid, 1, 0x1000),
		"huge data length":  withWord(valid, 4, ^uint64(0)),
		"huge sig length":   withWord(valid, 6, ^uint64(0)>>1),
		"offset overflow":   withWord(valid, 0, ^uint64(0)),
		"high bytes in len": withHighByte(valid, 4),
		// AD-1267: abi.encode pads with zeros; a non-zero padding byte is not its encoding
		"data padding":      withByte(valid, 160+4, 1),
		"data padding last": withByte(valid, 160+31, 0x80),
		"signature padding": withByte(validPadded, 224+33, 1),
	}

	for name, input := range inputs {
		t.Run(name, func(t *testing.T) {
			_, err := prec.run(input, types.ZeroAddress, nil)
			require.ErrorIs(t, err, runtime.ErrInvalidInputData)
		})
	}
}

func withWord(input []byte, word int, v uint64) []byte {
	out := append([]byte{}, input...)
	binary.BigEndian.PutUint64(out[word*32+24:], v)

	return out
}

func withByte(input []byte, offset int, v byte) []byte {
	out := append([]byte{}, input...)
	out[offset] = v

	return out
}

func withHighByte(input []byte, word int) []byte {
	out := append([]byte{}, input...)
	out[word*32] = 1

	return out
}

func Test_bitcoinVerifySignaturePrecompile_Gas(t *testing.T) {
	prec := &bitcoinVerifySignaturePrecompile{}
	key := [32]byte{7}

	witness := func(count int) []byte {
		return append(append(append([]byte{}, key[:]...), byte(count)), make([]byte, 66*count)...)
	}

	gas := func(input []byte) uint64 { return prec.gas(input, nil) }

	require.Equal(t, uint64(30_000), BitcoinVerifySignatureBaseGas)
	require.Equal(t, uint64(3_500), BitcoinVerifySignatureGasPerSignature)
	require.Equal(t, 80, BitcoinVerifySignatureMaxWitnessSignatures)
	require.Equal(t, uint64(310_000), BitcoinVerifySignatureMaxGas)

	t.Run("proof of possession", func(t *testing.T) {
		require.Equal(t, uint64(30_000), gas(encodeBitcoinVerifySignature(t, []byte("m"), make([]byte, 64), key, false)))
		// the witness count is not read when isTx is false
		require.Equal(t, uint64(30_000), gas(encodeBitcoinVerifySignature(t, []byte("m"), witness(40), key, false)))
	})

	t.Run("witness", func(t *testing.T) {
		for count, want := range map[int]uint64{0: 30_000, 1: 33_500, 2: 37_000, 72: 282_000, 80: 310_000} {
			require.Equal(t, want, gas(encodeBitcoinVerifySignature(t, []byte("r"), witness(count), key, true)), "count %d", count)
		}
	})

	t.Run("gas depends on the count byte, not on the actual length", func(t *testing.T) {
		w := witness(2)
		w[32] = 5

		require.Equal(t, uint64(30_000+5*3_500), gas(encodeBitcoinVerifySignature(t, []byte("r"), w, key, true)))
	})

	t.Run("count above the cap or unreadable is the cap", func(t *testing.T) {
		for _, w := range [][]byte{witness(0)[:32], witness(0)[:0], nil, {}, key[:16]} {
			require.Equal(t, BitcoinVerifySignatureMaxGas, gas(encodeBitcoinVerifySignature(t, []byte("r"), w, key, true)))
		}

		for _, count := range []byte{81, 100, 0xfc, 0xfd, 0xfe, 0xff} {
			w := witness(0)
			w[32] = count

			require.Equal(t, BitcoinVerifySignatureMaxGas, gas(encodeBitcoinVerifySignature(t, []byte("r"), w, key, true)), "count %d", count)
		}
	})

	t.Run("malformed input is the base gas", func(t *testing.T) {
		for _, in := range [][]byte{nil, {1, 2, 3}, make([]byte, 128), make([]byte, 1000)} {
			require.Equal(t, uint64(30_000), gas(in))
		}
	})

	t.Run("is the same as the contract formula for real witnesses", func(t *testing.T) {
		f := bitcointest.New(t, 4, 72, 1)
		payment, fee := f.Witnesses(t, 0)

		require.Equal(t, uint64(30_000+72*3_500), gas(encodeBitcoinVerifySignature(t, f.Record, payment, f.PaymentKey(0), true)))
		require.Equal(t, uint64(30_000+2*3_500), gas(encodeBitcoinVerifySignature(t, f.Record, fee, f.FeeKey(0), true)))
	})
}

func Test_bitcoinVerifySignaturePrecompile_Run(t *testing.T) {
	// the full Precompiled.Run path: lookup by address, gas accounting, out of gas
	p := NewPrecompiled()
	forks := chain.AllForksEnabled.At(0)
	f := bitcointest.New(t, 4, 5, 2)
	payment, fee := f.Witnesses(t, 3)

	popMessage, popMessage2 := bytes32("pop"), bytes32("pop2")

	pop, err := f.Wallets[3].MultiSig.SignPoP(popMessage)
	require.NoError(t, err)

	cases := []struct {
		name    string
		input   []byte
		gas     uint64
		wantRet []byte
	}{
		{"pop", encodeBitcoinVerifySignature(t, popMessage, pop, f.PaymentKey(3), false), 30_000, abiBoolTrue},
		{"pop invalid", encodeBitcoinVerifySignature(t, popMessage2, pop, f.PaymentKey(3), false), 30_000, abiBoolFalse},
		{"payment", encodeBitcoinVerifySignature(t, f.Record, payment, f.PaymentKey(3), true), 30_000 + 5*3_500, abiBoolTrue},
		{"fee", encodeBitcoinVerifySignature(t, f.Record, fee, f.FeeKey(3), true), 30_000 + 4*3_500, abiBoolTrue},
		{"invalid", encodeBitcoinVerifySignature(t, f.Record, payment, f.FeeKey(3), true), 30_000 + 5*3_500, abiBoolFalse},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			contract := func(gas uint64) *runtime.Contract {
				return &runtime.Contract{CodeAddress: contracts.BitcoinVerifySignaturePrecompile, Input: c.input, Gas: gas}
			}

			require.True(t, p.CanRun(contract(0), nil, &forks))

			res := p.Run(contract(c.gas+1234), nil, &forks)
			require.NoError(t, res.Err)
			require.Equal(t, c.wantRet, res.ReturnValue)
			require.Equal(t, uint64(1234), res.GasLeft)

			// exactly the formula is enough, one less is out of gas
			res = p.Run(contract(c.gas), nil, &forks)
			require.NoError(t, res.Err)
			require.Equal(t, uint64(0), res.GasLeft)

			res = p.Run(contract(c.gas-1), nil, &forks)
			require.ErrorIs(t, res.Err, runtime.ErrOutOfGas)
			require.Empty(t, res.ReturnValue)
		})
	}

	t.Run("before the fork the address is not a precompile and is not warm", func(t *testing.T) {
		pre := forks
		pre.BitcoinPrecompile = false

		contract := &runtime.Contract{CodeAddress: contracts.BitcoinVerifySignaturePrecompile}

		require.False(t, p.CanRun(contract, nil, &pre))
		require.True(t, p.CanRun(contract, nil, &forks))
		require.NotContains(t, p.AddrsFor(&pre), contracts.BitcoinVerifySignaturePrecompile)
		require.Contains(t, p.AddrsFor(&forks), contracts.BitcoinVerifySignaturePrecompile)
		// every other precompile is untouched
		require.Len(t, p.AddrsFor(&pre), len(p.AddrsFor(&forks))-1)
		require.Contains(t, p.AddrsFor(&pre), contracts.SolanaVerifySignaturePrecompile)
	})

	t.Run("malformed input fails and keeps no gas", func(t *testing.T) {
		res := p.Run(&runtime.Contract{CodeAddress: contracts.BitcoinVerifySignaturePrecompile, Input: []byte{1, 2, 3}, Gas: 100_000},
			nil, &forks)
		require.ErrorIs(t, res.Err, runtime.ErrInvalidInputData)
		require.Equal(t, uint64(0), res.GasLeft)
	})

	t.Run("witness with an inflated count is charged the cap and rejected", func(t *testing.T) {
		w := append(append([]byte{}, keyBytes(f.PaymentKey(3))...), 200)
		input := encodeBitcoinVerifySignature(t, f.Record, w, f.PaymentKey(3), true)

		res := p.Run(&runtime.Contract{CodeAddress: contracts.BitcoinVerifySignaturePrecompile, Input: input, Gas: 400_000},
			nil, &forks)
		require.NoError(t, res.Err)
		require.Equal(t, abiBoolFalse, res.ReturnValue)
		require.Equal(t, uint64(400_000-310_000), res.GasLeft)
	})
}

// bitcoinVectorFile is the batch record v1 test vector file shared with the bitcoin-infrastructure
// wallet package and the other Skyline implementations.
type bitcoinVectorFile struct {
	Valid []struct {
		Name      string `json:"name"`
		RecordHex string `json:"record_hex"`
		Witnesses []struct {
			Validator  int    `json:"validator"`
			XOnlyKey   string `json:"xonly_key"`
			WitnessHex string `json:"witness_hex"`
		} `json:"witnesses"`
	} `json:"valid"`
	Invalid []struct {
		Name       string `json:"name"`
		RecordHex  string `json:"record_hex"`
		WitnessHex string `json:"witness_hex"`
		XOnlyKey   string `json:"xonly_key"`
	} `json:"invalid"`
}

func Test_bitcoinVerifySignaturePrecompile_TestVectors(t *testing.T) {
	raw, err := os.ReadFile("fixtures/bitcoin-batch-record-v1-vectors.json")
	require.NoError(t, err)

	var vectors bitcoinVectorFile

	require.NoError(t, json.Unmarshal(raw, &vectors))
	require.NotEmpty(t, vectors.Valid)

	key := func(s string) (k [32]byte) {
		b, err := hex.DecodeString(s)
		require.NoError(t, err)
		require.Len(t, b, 32)
		copy(k[:], b)

		return k
	}

	prec := &bitcoinVerifySignaturePrecompile{}

	for _, v := range vectors.Valid {
		record, err := hex.DecodeString(v.RecordHex)
		require.NoError(t, err)
		require.NotEmpty(t, v.Witnesses)

		for _, w := range v.Witnesses {
			witness, err := hex.DecodeString(w.WitnessHex)
			require.NoError(t, err)

			input := encodeBitcoinVerifySignature(t, record, witness, key(w.XOnlyKey), true)

			t.Run(fmt.Sprintf("%s/validator %d/%s", v.Name, w.Validator, w.XOnlyKey[:8]), func(t *testing.T) {
				out, err := prec.run(input, types.ZeroAddress, nil)
				require.NoError(t, err)
				require.Equal(t, abiBoolTrue, out)
				require.Equal(t, BitcoinVerifySignatureBaseGas+BitcoinVerifySignatureGasPerSignature*uint64(witness[32]), prec.gas(input, nil))
			})
		}
	}

	for _, v := range vectors.Invalid {
		if v.WitnessHex == "" || v.XOnlyKey == "" {
			continue
		}

		record, err := hex.DecodeString(v.RecordHex)
		require.NoError(t, err)

		witness, err := hex.DecodeString(v.WitnessHex)
		require.NoError(t, err)

		t.Run("invalid/"+v.Name, func(t *testing.T) {
			out, err := prec.run(encodeBitcoinVerifySignature(t, record, witness, key(v.XOnlyKey), true), types.ZeroAddress, nil)
			require.NoError(t, err)
			require.Equal(t, abiBoolFalse, out)
		})
	}
}

// The ABI parser accepts exactly what the ethgo encoder produces for the same arguments.
func Test_bitcoinVerifySignaturePrecompile_ParserMatchesABIEncoder(t *testing.T) {
	for _, dataLen := range []int{0, 1, 31, 32, 33, 64, 1000} {
		for _, sigLen := range []int{0, 1, 32, 33, 64, 65, 5287} {
			data := make([]byte, dataLen)
			sig := make([]byte, sigLen)

			for i := range data {
				data[i] = byte(i + 1)
			}

			for i := range sig {
				sig[i] = byte(0xA0 + i)
			}

			for _, isTx := range []bool{false, true} {
				in, err := parseBitcoinVerifySignatureInput(encodeBitcoinVerifySignature(t, data, sig, [32]byte{9}, isTx))
				require.NoError(t, err)
				require.Equal(t, data, in.data)
				require.Equal(t, sig, in.signature)
				require.Equal(t, [32]byte{9}, [32]byte(in.key))
				require.Equal(t, isTx, in.isTx)
			}
		}
	}
}

func keyBytes(k [32]byte) []byte { return k[:] }

// bytes32 returns the sha256 of s, a 32-byte message like the registration message hash.
func bytes32(s string) []byte {
	h := sha256.Sum256([]byte(s))

	return h[:]
}

// AD-1267: a malformed witness is rejected before the record is decoded: decoding a 20 kB record allocates
// hundreds of objects (see decodeAllocs), rejecting the witness a few.
func Test_bitcoinVerifySignaturePrecompile_WitnessIsCheckedBeforeRecord(t *testing.T) {
	f := bitcointest.NewMaxRecord(t, 4, true)
	payment, _ := f.Witnesses(t, 1)
	key := f.PaymentKey(1)

	allocs := func(witness []byte) float64 {
		input := encodeBitcoinVerifySignature(t, f.Record, witness, key, true)

		return testing.AllocsPerRun(20, func() {
			out, err := (&bitcoinVerifySignaturePrecompile{}).run(input, types.ZeroAddress, nil)
			require.NoError(t, err)
			require.Equal(t, abiBoolFalse, out)
		})
	}

	// the same witness, valid but for the record: the record is decoded and many objects allocated
	otherRecord := bitcointest.New(t, 4, 1, 1)
	otherInput := encodeBitcoinVerifySignature(t, otherRecord.Record, payment, key, true)
	decodeAllocs := testing.AllocsPerRun(5, func() {
		_, _ = (&bitcoinVerifySignaturePrecompile{}).run(otherInput, types.ZeroAddress, nil)
	})
	require.Greater(t, decodeAllocs, 100.0)

	offCurve := append([]byte{}, payment...)
	for i := range 32 {
		offCurve[i] = 0xff
	}

	for name, witness := range map[string][]byte{
		"truncated by one byte": payment[:len(payment)-1],
		"one byte too long":     append(append([]byte{}, payment...), 0),
		"zero count":            append(append([]byte{}, payment[:32]...), 0),
		"no count":              payment[:32],
	} {
		require.Less(t, allocs(witness), 30.0, name)
	}

	// the key is not on the curve: the contract passes the same bytes, and neither is a key
	input := encodeBitcoinVerifySignature(t, f.Record, offCurve, [32]byte(offCurve[:32]), true)
	require.Less(t, testing.AllocsPerRun(20, func() {
		out, err := (&bitcoinVerifySignaturePrecompile{}).run(input, types.ZeroAddress, nil)
		require.NoError(t, err)
		require.Equal(t, abiBoolFalse, out)
	}), 30.0)
}
