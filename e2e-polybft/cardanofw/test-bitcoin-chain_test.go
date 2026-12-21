package cardanofw

import (
	"context"
	"math/big"
	"testing"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/provider"
	carwallet "github.com/Ethernal-Tech/cardano-infrastructure/wallet"
	"github.com/stretchr/testify/require"
)

// The tests in this file need no bitcoind and no running system. AD-1283 covers the framework's
// Bitcoin support; the guards below were added after review of it.

func TestWeiToSatExact(t *testing.T) {
	t.Parallel()

	huge, _ := new(big.Int).SetString("1"+"000000000000000000000000000000", 10) // 10^30 wei

	cases := []struct {
		name    string
		wei     *big.Int
		want    uint64
		wantErr string
	}{
		{name: "zero", wei: big.NewInt(0), want: 0},
		{name: "one sat", wei: big.NewInt(10_000_000_000), want: 1},
		{name: "one btc", wei: SatToWei(big.NewInt(100_000_000)), want: 100_000_000},
		{name: "nil", wei: nil, wantErr: "nil"},
		{name: "negative", wei: big.NewInt(-10_000_000_000), wantErr: "negative"},
		{name: "not a multiple", wei: big.NewInt(10_000_000_001), wantErr: "whole number of satoshis"},
		{name: "less than a sat", wei: big.NewInt(1), wantErr: "whole number of satoshis"},
		{name: "over range", wei: huge, wantErr: "too large"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := weiToSatExact(tc.wei)
			if tc.wantErr != "" {
				require.ErrorContains(t, err, tc.wantErr)

				return
			}

			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}

func TestBitcoinNoteReceiver(t *testing.T) {
	t.Parallel()

	cardanoAddr := "addr_test1vq6xsx99frfepnsjuhzac48vl9s2lc9awkvfknkgs89srqqslj660"
	evmAddr := "0x1111111111111111111111111111111111111111"
	solanaAddr := "11111111111111111111111111111112"

	parsed, err := carwallet.NewCardanoAddressFromString(cardanoAddr)
	require.NoError(t, err)

	t.Run("cardano chains", func(t *testing.T) {
		t.Parallel()

		for _, chain := range []ChainID{ChainIDPrime, ChainIDVector, ChainIDCardano} {
			r, err := bitcoinNoteReceiver(chain, cardanoAddr)
			require.NoError(t, err, chain)
			require.Equal(t, parsed.GetBytes(), r.Bytes, chain)
		}

		_, err := bitcoinNoteReceiver(ChainIDPrime, "not an address")
		require.Error(t, err)
	})

	t.Run("evm chains", func(t *testing.T) {
		t.Parallel()

		r, err := bitcoinNoteReceiver(ChainIDNexus, evmAddr)
		require.NoError(t, err)
		require.Len(t, r.Bytes, 20)

		_, err = bitcoinNoteReceiver(ChainIDPolygon, "0xzz")
		require.Error(t, err)
	})

	t.Run("solana", func(t *testing.T) {
		t.Parallel()

		r, err := bitcoinNoteReceiver(ChainIDSolana, solanaAddr)
		require.NoError(t, err)
		require.Len(t, r.Bytes, 32)

		_, err = bitcoinNoteReceiver(ChainIDSolana, "0")
		require.Error(t, err)
	})

	t.Run("unsupported chain", func(t *testing.T) {
		t.Parallel()

		_, err := bitcoinNoteReceiver(ChainIDBitcoin, evmAddr)
		require.ErrorContains(t, err, "unsupported destination chain")

		_, err = bitcoinNoteReceiver("unknown", evmAddr)
		require.ErrorContains(t, err, "unsupported destination chain")
	})
}

func TestNewBitcoinDeposit(t *testing.T) {
	t.Parallel()

	const evmAddr = "0x1111111111111111111111111111111111111111"

	params := func() BridgingRequestParams {
		return BridgingRequestParams{
			DestChainID: ChainIDNexus,
			Receivers: map[string]ReceiverAmount{
				evmAddr: {Amount: SatToWei(big.NewInt(100_000))},
			},
			FeeAmount:    SatToWei(big.NewInt(1_000)),
			OperationFee: SatToWei(big.NewInt(500)),
		}
	}

	t.Run("fee mapping", func(t *testing.T) {
		t.Parallel()

		d, err := newBitcoinDeposit(params())
		require.NoError(t, err)
		require.EqualValues(t, 100_000, d.Amount)
		require.EqualValues(t, 1_000, d.BridgingFee)
		require.EqualValues(t, 500, d.OperationFee)
		require.Equal(t, ChainIDToInt(ChainIDNexus), d.DstChainID)
		require.Len(t, d.Receiver.Bytes, 20)
	})

	t.Run("operation fee defaults to zero", func(t *testing.T) {
		t.Parallel()

		p := params()
		p.OperationFee = nil

		d, err := newBitcoinDeposit(p)
		require.NoError(t, err)
		require.Zero(t, d.OperationFee)
	})

	t.Run("bridging fee is required", func(t *testing.T) {
		t.Parallel()

		p := params()
		p.FeeAmount = nil

		_, err := newBitcoinDeposit(p)
		require.ErrorContains(t, err, "bridging fee")
	})

	t.Run("amounts must be whole satoshis", func(t *testing.T) {
		t.Parallel()

		p := params()
		p.OperationFee = big.NewInt(1)

		_, err := newBitcoinDeposit(p)
		require.ErrorContains(t, err, "operation fee")

		p = params()
		p.Receivers[evmAddr] = ReceiverAmount{Amount: big.NewInt(-1)}

		_, err = newBitcoinDeposit(p)
		require.ErrorContains(t, err, "amount")
	})

	t.Run("exactly one receiver", func(t *testing.T) {
		t.Parallel()

		p := params()
		p.Receivers = nil

		_, err := newBitcoinDeposit(p)
		require.ErrorContains(t, err, "exactly one receiver")

		p = params()
		p.Receivers["0x2222222222222222222222222222222222222222"] = ReceiverAmount{Amount: big.NewInt(0)}

		_, err = newBitcoinDeposit(p)
		require.ErrorContains(t, err, "exactly one receiver")
	})
}

func TestBitcoinPayees(t *testing.T) {
	t.Parallel()

	payees, err := bitcoinPayees([]GenericTxReceiver{
		{Addr: "a", Amount: SatToWei(big.NewInt(10))},
		{Addr: "b", Amount: SatToWei(big.NewInt(20))},
	})
	require.NoError(t, err)
	require.Len(t, payees, 2)
	require.EqualValues(t, 10, payees[0].Amount)
	require.Equal(t, "b", payees[1].Addr)
	require.EqualValues(t, 20, payees[1].Amount)

	_, err = bitcoinPayees(nil)
	require.Error(t, err)

	_, err = bitcoinPayees([]GenericTxReceiver{{Addr: "a", Amount: big.NewInt(1)}})
	require.ErrorContains(t, err, "satoshis")

	_, err = bitcoinPayees([]GenericTxReceiver{
		{Addr: "a", Amount: SatToWei(big.NewInt(1)), NativeTokens: []GenericTokenAmount{{}}},
	})
	require.ErrorContains(t, err, "no native tokens")
}

func TestBitcoinBalance(t *testing.T) {
	t.Parallel()

	require.Zero(t, big.NewInt(0).Cmp(bitcoinBalance(nil)[carwallet.AdaTokenName]))

	got := bitcoinBalance([]provider.Utxo{{Value: 100_000_000}, {Value: 5}})
	require.Len(t, got, 1)
	require.Zero(t, SatToWei(big.NewInt(100_000_005)).Cmp(got[carwallet.AdaTokenName]))
}

// the chain methods that need the node fail with a clear error when RunChain did not start it
func TestBitcoinChainWithoutNode(t *testing.T) {
	t.Parallel()

	chain, err := NewTestBitcoinChain(NewBitcoinChainConfig(true))
	require.NoError(t, err)

	bc, ok := chain.(*TestBitcoinChain)
	require.True(t, ok)

	ctx := context.Background()

	require.ErrorIs(t, bc.FundWallets(ctx), errBitcoinNodeNotRunning)
	require.ErrorIs(t, bc.PopulateApexSystem(t, &ApexSystem{}), errBitcoinNodeNotRunning)

	_, err = bc.GetAddressBalance(ctx, "addr")
	require.ErrorIs(t, err, errBitcoinNodeNotRunning)

	// BTC is asked for by its chain specific name or the currency key; any other token is refused
	// before the node is needed
	for _, tokenName := range []string{BitcoinCurrencyChainSpecific, carwallet.AdaTokenName} {
		_, err = bc.GetAddressBalanceWithTokenName(ctx, "addr", tokenName)
		require.ErrorIs(t, err, errBitcoinNodeNotRunning, tokenName)
	}

	_, err = bc.GetAddressBalanceWithTokenName(ctx, "addr", WBTCTokenName)
	require.ErrorContains(t, err, "BTC is the only token")

	_, err = bc.BridgingRequest(BridgingRequestParams{})
	require.ErrorIs(t, err, errBitcoinNodeNotRunning)

	_, err = bc.SendTx(ctx, "", nil, nil, 0)
	require.ErrorIs(t, err, errBitcoinNodeNotRunning)

	_, err = bc.FundHotWallet(ctx, "", SatToWei(big.NewInt(100_000)))
	require.ErrorIs(t, err, errBitcoinNodeNotRunning)

	// GenerateChainConfigs is a no-op while Bitcoin is out of the validator components
	require.NoError(t, bc.GenerateChainConfigs(0, nil))

	bc.config.InValidatorComponents = true
	require.ErrorIs(t, bc.GenerateChainConfigs(0, nil), errBitcoinNodeNotRunning)
}

func TestNewTestBitcoinChainConfigGuards(t *testing.T) {
	t.Parallel()

	// disabled: a dummy chain and no treasury key
	cfg := NewBitcoinChainConfig(false)
	require.Empty(t, cfg.TreasuryAddress)

	chain, err := NewTestBitcoinChain(cfg)
	require.NoError(t, err)
	require.NotNil(t, chain)

	_, isBitcoin := chain.(*TestBitcoinChain)
	require.False(t, isBitcoin)

	// enabled later: the treasury is generated by the chain
	cfg.IsEnabled = true
	_, err = NewTestBitcoinChain(cfg)
	require.NoError(t, err)
	require.NotEmpty(t, cfg.TreasuryAddress)

	// only regtest is supported
	cfg = NewBitcoinChainConfig(true)
	cfg.Network = "mainnet"

	_, err = NewTestBitcoinChain(cfg)
	require.ErrorContains(t, err, "regtest only")
}
