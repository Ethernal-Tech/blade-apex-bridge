package precompiled

import (
	"math/big"
	"testing"

	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/stretchr/testify/require"
)

// Edge cases of the ecrecover precompile, pinned when btcec/v2 moved from v2.3.4 to v2.5.1 and
// secp256k1/v4 from v4.4.0 to v4.4.1 (the Bitcoin precompile pulled the new versions in).
// Their results are fixed by the EVM, not by the library: a library change must not alter them.

var secp256k1Order, _ = new(big.Int).SetString("fffffffffffffffffffffffffffffffebaaedce6af48a03bbfd25e8cd0364141", 16)

func ecrecoverCall(t *testing.T, hash []byte, v byte, r, s *big.Int) []byte {
	t.Helper()

	input := make([]byte, 128)
	copy(input, hash)

	input[63] = v
	r.FillBytes(input[64:96])
	s.FillBytes(input[96:128])

	out, err := (&ecrecover{&Precompiled{}}).run(input, types.ZeroAddress, nil)
	require.NoError(t, err)

	return out
}

func Test_ecrecover_EdgeCases(t *testing.T) {
	key, err := crypto.GenerateECDSAPrivateKey()
	require.NoError(t, err)

	hash := crypto.Keccak256([]byte("ecrecover edge cases"))

	sig, err := crypto.Sign(key, hash)
	require.NoError(t, err)

	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:64])
	v := sig[64] + 27

	want := make([]byte, 32)
	copy(want[12:], crypto.PubKeyToAddress(&key.PublicKey).Bytes())

	one := big.NewInt(1)

	require.Equal(t, want, ecrecoverCall(t, hash, v, r, s), "valid signature")

	t.Run("high-S is accepted by the precompile (Frontier rules) and recovers the same key", func(t *testing.T) {
		highS := new(big.Int).Sub(secp256k1Order, s) // s was low, so this is high
		require.Equal(t, 1, highS.Cmp(new(big.Int).Rsh(secp256k1Order, 1)))

		// (r, N-s) with the opposite recovery id is the same signature
		require.Equal(t, want, ecrecoverCall(t, hash, 27+28-v, r, highS))
	})

	t.Run("zero and out of range r and s give no output", func(t *testing.T) {
		for name, c := range map[string][2]*big.Int{
			"r=0":     {big.NewInt(0), s},
			"s=0":     {r, big.NewInt(0)},
			"r=s=0":   {big.NewInt(0), big.NewInt(0)},
			"r=N":     {secp256k1Order, s},
			"s=N":     {r, secp256k1Order},
			"r=N+1":   {new(big.Int).Add(secp256k1Order, one), s},
			"s=2^256": {r, new(big.Int).Sub(new(big.Int).Lsh(one, 256), one)},
		} {
			require.Empty(t, ecrecoverCall(t, hash, v, c[0], c[1]), name)
		}
	})

	t.Run("bad v gives no output", func(t *testing.T) {
		for _, bad := range []byte{0, 1, 26, 29, 30, 255} {
			require.Empty(t, ecrecoverCall(t, hash, bad, r, s), "v=%d", bad)
		}
	})

	t.Run("v with a non-zero high part gives no output", func(t *testing.T) {
		input := make([]byte, 128)
		copy(input, hash)

		input[40] = 1
		input[63] = v

		r.FillBytes(input[64:96])
		s.FillBytes(input[96:128])

		out, err := (&ecrecover{&Precompiled{}}).run(input, types.ZeroAddress, nil)
		require.NoError(t, err)
		require.Empty(t, out)
	})

	t.Run("wrong hash recovers another address, not an error", func(t *testing.T) {
		out := ecrecoverCall(t, crypto.Keccak256([]byte("another")), v, r, s)

		require.Len(t, out, 32)
		require.NotEqual(t, want, out)
	})
}
