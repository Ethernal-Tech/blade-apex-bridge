package btcfw

import (
	"testing"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/txbuilder"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/stretchr/testify/require"
)

func TestNewReceiveAddress(t *testing.T) {
	t.Parallel()

	classOf := map[ScriptClass]txscript.ScriptClass{
		ScriptClassP2PKH:  txscript.PubKeyHashTy,
		ScriptClassP2SH:   txscript.ScriptHashTy,
		ScriptClassP2WPKH: txscript.WitnessV0PubKeyHashTy,
		ScriptClassP2WSH:  txscript.WitnessV0ScriptHashTy,
		ScriptClassP2TR:   txscript.WitnessV1TaprootTy,
	}

	require.Len(t, ScriptClasses, len(classOf))

	for _, class := range ScriptClasses {
		addr, err := NewReceiveAddress(class, common.NetworkRegtest)
		require.NoError(t, err, class)

		pkScript, err := wallet.PkScriptFromAddress(addr, common.NetworkRegtest)
		require.NoError(t, err, class)
		require.Equal(t, classOf[class], txscript.GetScriptClass(pkScript), "%s address %s", class, addr)

		// the written-out limit is Bitcoin Core's, and the bridge's txbuilder agrees with it
		dust, err := class.DustLimit()
		require.NoError(t, err)
		require.Equal(t, txbuilder.DustThreshold(pkScript), dust, class)
		require.NoError(t, txbuilder.ValidateOutput(pkScript, dust), class)
		require.Error(t, txbuilder.ValidateOutput(pkScript, dust-1), class)

		other, err := NewReceiveAddress(class, common.NetworkRegtest)
		require.NoError(t, err)
		require.NotEqual(t, addr, other, "every address is new")
	}

	_, err := NewReceiveAddress("P2MS", common.NetworkRegtest)
	require.Error(t, err)

	_, err = ScriptClass("P2MS").DustLimit()
	require.Error(t, err)
}
