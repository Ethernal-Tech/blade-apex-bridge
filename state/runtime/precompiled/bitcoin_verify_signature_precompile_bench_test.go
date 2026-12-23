package precompiled

import (
	"fmt"
	"testing"

	"github.com/0xPolygon/polygon-edge/helper/hex"
	"github.com/0xPolygon/polygon-edge/state/runtime/precompiled/bitcointest"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/stretchr/testify/require"
)

func Test_bitcoinVerifySignaturePrecompile_MaxRecord(t *testing.T) {
	for _, n := range []int{4, 20} {
		for _, many := range []bool{false, true} {
			f := bitcointest.NewMaxRecord(t, n, many)
			payment, fee := f.Witnesses(t, 3)

			require.Equal(t, 1, int(payment[32]))
			require.Greater(t, len(f.Record), 15_000)

			require.Equal(t, abiBoolTrue, runBitcoin(t, encodeBitcoinVerifySignature(t, f.Record, payment, f.PaymentKey(3), true)))
			require.Equal(t, abiBoolTrue, runBitcoin(t, encodeBitcoinVerifySignature(t, f.Record, fee, f.FeeKey(3), true)))
		}
	}
}

// BenchmarkBitcoinVerifySignature measures run() against the gas that gas() charges. The cost
// relative to the ecrecover precompile (3,000 gas) is the cost in gas:
//
//	gasCost = ns/op(case) / ns/op(ecrecover) * 3000, to be compared with the gas-charged metric.
func BenchmarkBitcoinVerifySignature(b *testing.B) {
	prec := &bitcoinVerifySignaturePrecompile{}

	bench := func(b *testing.B, input []byte) {
		b.Helper()

		b.ReportMetric(float64(prec.gas(input, nil)), "gas-charged")
		b.ReportAllocs()
		b.ResetTimer()

		for range b.N {
			out, err := prec.run(input, types.ZeroAddress, nil)
			if err != nil || string(out) != string(abiBoolTrue) {
				b.Fatalf("run failed: %v %x", err, out)
			}
		}
	}

	b.Run("ecrecover", func(b *testing.B) {
		input, err := hex.DecodeString(ecrecoverInput)
		require.NoError(b, err)

		e := &ecrecover{&Precompiled{}}

		b.ReportMetric(3000, "gas-charged")
		b.ResetTimer()

		for range b.N {
			if _, err := e.run(input, types.ZeroAddress, nil); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("pop", func(b *testing.B) {
		f := bitcointest.New(b, 4, 1, 1)
		sig, err := f.Wallets[0].MultiSig.SignPoP(make([]byte, 32))
		require.NoError(b, err)

		bench(b, encodeBitcoinVerifySignature(b, make([]byte, 32), sig, f.PaymentKey(0), false))
	})

	for _, c := range []struct {
		name         string
		n, bridge, f int
	}{
		{"n4/payment-1", 4, 1, 1},
		{"n4/payment-10", 4, 10, 1},
		{"n4/payment-40", 4, 40, 1},
		{"n4/payment-72", 4, 72, 1},
		{"n10/payment-38", 10, 38, 1},
		{"n20/payment-1", 20, 1, 1},
		{"n20/payment-20", 20, 20, 1},
	} {
		b.Run(c.name, func(b *testing.B) {
			f := bitcointest.New(b, c.n, c.bridge, c.f)
			payment, _ := f.Witnesses(b, 0)

			bench(b, encodeBitcoinVerifySignature(b, f.Record, payment, f.PaymentKey(0), true))
		})
	}

	for _, c := range []struct {
		name         string
		n, bridge, f int
	}{
		{"n4/fee-b+cancel-2", 4, 1, 1},
		{"n4/fee-b+cancel-20", 4, 1, 10},
		{"n4/fee-b+cancel-80", 4, 1, 40},
		{"n20/fee-b+cancel-2", 20, 1, 1},
	} {
		b.Run(c.name, func(b *testing.B) {
			f := bitcointest.New(b, c.n, c.bridge, c.f)
			_, fee := f.Witnesses(b, 0)

			bench(b, encodeBitcoinVerifySignature(b, f.Record, fee, f.FeeKey(0), true))
		})
	}

	b.Run("n4/runes-150-receivers", func(b *testing.B) {
		f := bitcointest.NewRunes(b, 4, 150)
		payment, _ := f.Witnesses(b, 0)

		bench(b, encodeBitcoinVerifySignature(b, f.Record, payment, f.PaymentKey(0), true))
	})

	for _, n := range []int{4, 20} {
		for _, c := range []struct {
			name string
			many bool
		}{{"max-record-large-script", false}, {"max-record-many-outputs", true}} {
			b.Run(fmt.Sprintf("n%d/payment-1/%s", n, c.name), func(b *testing.B) {
				f := bitcointest.NewMaxRecord(b, n, c.many)
				payment, _ := f.Witnesses(b, 0)

				b.Logf("record %d bytes", len(f.Record))
				bench(b, encodeBitcoinVerifySignature(b, f.Record, payment, f.PaymentKey(0), true))
			})
		}
	}
}
