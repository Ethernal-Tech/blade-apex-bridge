package precompiled

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/0xPolygon/polygon-edge/chain"
	"github.com/0xPolygon/polygon-edge/helper/hex"
	"github.com/0xPolygon/polygon-edge/state/runtime"
	"github.com/0xPolygon/polygon-edge/state/runtime/precompiled/bitcointest"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/stretchr/testify/require"
)

// bitcoinFuzzSeeds returns valid precompile inputs: a proof of possession, payment and fee
// witnesses of generated batches, and the shared test vectors.
func bitcoinFuzzSeeds(tb testing.TB) [][]byte {
	tb.Helper()

	var seeds [][]byte

	enc := func(data, sig []byte, key [32]byte, isTx bool) []byte {
		out, err := bitcoinVerifyInputABIType.Encode(map[string]interface{}{"0": data, "1": sig, "2": key, "3": isTx})
		require.NoError(tb, err)

		return out
	}

	f := bitcointest.New(tb, 4, 3, 2)
	payment, fee := f.Witnesses(tb, 0)

	pop, err := f.Wallets[0].MultiSig.SignPoP(bytes32("pop"))
	require.NoError(tb, err)

	seeds = append(seeds,
		enc(bytes32("pop"), pop, f.PaymentKey(0), false),
		enc(f.Record, payment, f.PaymentKey(0), true),
		enc(f.Record, fee, f.FeeKey(0), true),
		enc(nil, nil, [32]byte{}, true),
	)

	withRunes := bitcointest.NewRunes(tb, 4, 2)
	payment, fee = withRunes.Witnesses(tb, 0)

	seeds = append(seeds,
		enc(withRunes.Record, payment, withRunes.PaymentKey(0), true),
		enc(withRunes.Record, fee, withRunes.FeeKey(0), true),
	)

	raw, err := os.ReadFile("fixtures/bitcoin-batch-record-v1-vectors.json")
	require.NoError(tb, err)

	var vectors bitcoinVectorFile

	require.NoError(tb, json.Unmarshal(raw, &vectors))

	for _, v := range vectors.Valid {
		record, err := hex.DecodeString(v.RecordHex)
		require.NoError(tb, err)

		for _, w := range v.Witnesses[:1] {
			witness, err := hex.DecodeString(w.WitnessHex)
			require.NoError(tb, err)

			key, err := hex.DecodeString(w.XOnlyKey)
			require.NoError(tb, err)

			seeds = append(seeds, enc(record, witness, [32]byte(key), true))
		}
	}

	return seeds
}

// checkBitcoinPrecompile calls gas and run on the input and checks what must hold for any input.
func checkBitcoinPrecompile(t *testing.T, input []byte) {
	t.Helper()

	prec := &bitcoinVerifySignaturePrecompile{}
	forks := &chain.ForksInTime{}

	gas := prec.gas(input, forks)
	require.Equal(t, gas, prec.gas(input, forks), "gas is not deterministic")
	require.GreaterOrEqual(t, gas, BitcoinVerifySignatureBaseGas)
	require.LessOrEqual(t, gas, BitcoinVerifySignatureMaxGas)

	out, err := prec.run(input, types.ZeroAddress, nil)
	if err != nil {
		require.ErrorIs(t, err, runtime.ErrInvalidInputData)
		require.Nil(t, out)

		return
	}

	require.True(t, string(out) == string(abiBoolTrue) || string(out) == string(abiBoolFalse), "unexpected output %x", out)

	out2, err := prec.run(input, types.ZeroAddress, nil)
	require.NoError(t, err)
	require.Equal(t, out, out2, "run is not deterministic")

	if string(out) == string(abiBoolTrue) {
		// a true answer is only given for an input that parses and, for a witness, whose size
		// is exactly what the charged gas pays for
		in, err := parseBitcoinVerifySignatureInput(input)
		require.NoError(t, err)

		if in.isTx {
			count := uint64(in.signature[bitcoinWitnessCountOffset])

			require.Equal(t, uint64(bitcoinWitnessCountOffset+1)+66*count, uint64(len(in.signature)))
			require.Equal(t, BitcoinVerifySignatureBaseGas+BitcoinVerifySignatureGasPerSignature*count, gas)
		} else {
			require.Equal(t, BitcoinVerifySignatureBaseGas, gas)
			require.Len(t, in.signature, 64)
		}
	}
}

// FuzzBitcoinVerifySignaturePrecompile feeds arbitrary bytes as the whole precompile input.
func FuzzBitcoinVerifySignaturePrecompile(f *testing.F) {
	for _, seed := range bitcoinFuzzSeeds(f) {
		f.Add(seed)
	}

	f.Fuzz(func(t *testing.T, input []byte) {
		checkBitcoinPrecompile(t, input)
	})
}

// FuzzBitcoinVerifySignaturePrecompileArgs fuzzes the four arguments and ABI-encodes them, so
// the mutations reach the record and witness decoders instead of stopping in the ABI parser.
func FuzzBitcoinVerifySignaturePrecompileArgs(f *testing.F) {
	for _, seed := range bitcoinFuzzSeeds(f) {
		in, err := parseBitcoinVerifySignatureInput(seed)
		require.NoError(f, err)

		f.Add(in.data, in.signature, in.key[:], in.isTx)
	}

	f.Fuzz(func(t *testing.T, data, signature, key []byte, isTx bool) {
		var k [32]byte

		copy(k[:], key)

		checkBitcoinPrecompile(t, encodeBitcoinVerifySignature(t, data, signature, k, isTx))
	})
}
