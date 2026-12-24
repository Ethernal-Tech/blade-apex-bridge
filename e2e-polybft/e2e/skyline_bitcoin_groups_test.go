package e2e

import (
	"context"
	"slices"
	"testing"

	"github.com/0xPolygon/polygon-edge/e2e-polybft/btcfw"
	"github.com/0xPolygon/polygon-edge/e2e-polybft/cardanofw"
	"github.com/stretchr/testify/require"
)

// The start of a system takes more than three minutes, so tests that need the same one are scenarios of one
// test and share it (AD-1290). A scenario may rely on what the ones before it leave: the bridge works, no
// request waits, the mempool is empty or about to be, and the background miner runs. It must leave the same.
// Balances, batches and transactions of the bridge are not zero when it begins.

// bitcoinSystem is the running system the scenarios of one test share, one after another. Its user has wBTC
// on Prime where the scenarios need it.
type bitcoinSystem struct {
	ctx  context.Context
	apex *cardanofw.ApexSystem
	btc  *cardanofw.TestBitcoinChain
	node *btcfw.Node
	user *cardanofw.TestApexUser
}

type bitcoinScenario struct {
	name string
	run  func(t *testing.T, system *bitcoinSystem)
	// always runs also where the redundant tests are skipped
	always bool
}

func newBitcoinSystem(
	ctx context.Context, apex *cardanofw.ApexSystem, btc *cardanofw.TestBitcoinChain,
) *bitcoinSystem {
	return &bitcoinSystem{ctx: ctx, apex: apex, btc: btc, node: btc.Node(), user: apex.Users[0]}
}

// run runs the scenarios in their order. After a failure the others do not run.
func (system *bitcoinSystem) run(t *testing.T, scenarios []bitcoinScenario) {
	t.Helper()

	for _, scenario := range scenarios {
		passed := t.Run(scenario.name, func(t *testing.T) {
			if !scenario.always && cardanofw.ShouldSkipE2RRedundantTests() {
				t.Skip()
			}

			scenario.run(t, system)
			require.True(t, system.apex.ApexBridgeProcessesRunning())
		})
		require.True(t, passed, "the system is in an unknown state, the scenarios after %s do not run", scenario.name)
	}
}

// newSpends returns a function that gives the bridge transactions mined since this call.
func (system *bitcoinSystem) newSpends(t *testing.T) func(t *testing.T) []cardanofw.BitcoinBridgeSpend {
	t.Helper()

	before := map[string]bool{}

	spends, err := system.btc.BridgeSpends(system.ctx)
	require.NoError(t, err)

	for _, spend := range spends {
		before[spend.TxID] = true
	}

	return func(t *testing.T) []cardanofw.BitcoinBridgeSpend {
		t.Helper()

		spends, err := system.btc.BridgeSpends(system.ctx)
		require.NoError(t, err)

		return slices.DeleteFunc(spends, func(spend cardanofw.BitcoinBridgeSpend) bool { return before[spend.TxID] })
	}
}

// Test_SkylineBitcoin_Basics runs the transfers, refunds and deposits that need nothing but a running bridge.
func Test_SkylineBitcoin_Basics(t *testing.T) {
	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 3)

	newBitcoinSystem(ctx, apex, btc).run(t, []bitcoinScenario{
		// first, because it checks what the setup has left on Blade
		{name: "HotWalletIncrement", run: scenarioHotWalletIncrement, always: true},
		// before the refunds: their payments are at the bridging address and not in the contract
		{name: "LiquidityInvariant", run: scenarioLiquidityInvariant},
		{name: "PrimeRoundTrip", run: scenarioPrimeRoundTrip, always: true},
		{name: "Refund", run: scenarioRefund, always: true},
		{name: "DepositRBF", run: scenarioDepositRBF, always: true},
		// last, because it checks the batches of all scenarios
		{name: "BatchTag", run: scenarioBatchTag, always: true},
	})
}

// Test_SkylineBitcoin_Outages stops parts of the bridge, or Bitcoin's blocks, and attacks it. Every request
// must be paid exactly once in the end.
func Test_SkylineBitcoin_Outages(t *testing.T) {
	if cardanofw.ShouldSkipE2RRedundantTests() {
		t.Skip()
	}

	ctx, cncl := context.WithCancel(context.Background())
	defer cncl()

	apex, btc := setupBitcoinSkyline(t, ctx, 2, 3)
	system := newBitcoinSystem(ctx, apex, btc)

	bridgeToPrime(t, ctx, apex, system.user, 10_000_000) // for the payouts of all scenarios

	system.run(t, []bitcoinScenario{
		{name: "NoTimeBasedFailure", run: scenarioNoTimeBasedFailure},
		{name: "RelayerDown", run: scenarioRelayerDown},
		{name: "ValidatorDown", run: scenarioValidatorDown},
		// last, because one validator has other keys after it
		{name: "SecurityTesting", run: scenarioSecurityTesting},
	})
}
