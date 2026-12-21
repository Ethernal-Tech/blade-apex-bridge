package btcfw

import (
	"crypto/sha256"
	"fmt"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/btcsuite/btcd/address/v2"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/txscript/v2"
)

// ScriptClass is a standard script type a Bitcoin payout can go to.
type ScriptClass string

const (
	ScriptClassP2PKH  ScriptClass = "P2PKH"
	ScriptClassP2SH   ScriptClass = "P2SH"
	ScriptClassP2WPKH ScriptClass = "P2WPKH"
	ScriptClassP2WSH  ScriptClass = "P2WSH"
	ScriptClassP2TR   ScriptClass = "P2TR"
)

// ScriptClasses are the receiver script classes the bridge pays to.
var ScriptClasses = []ScriptClass{
	ScriptClassP2PKH, ScriptClassP2SH, ScriptClassP2WPKH, ScriptClassP2WSH, ScriptClassP2TR,
}

// DustLimit is the smallest standard output value of the class in satoshis, as Bitcoin Core sets
// it at its default dust relay fee of 3 sat/vB. The values are written out, not computed with the
// bridge's own txbuilder, so that a test using them checks the bridge against Bitcoin Core.
func (c ScriptClass) DustLimit() (int64, error) {
	switch c {
	case ScriptClassP2PKH:
		return 546, nil
	case ScriptClassP2SH:
		return 540, nil
	case ScriptClassP2WPKH:
		return 294, nil
	case ScriptClassP2WSH, ScriptClassP2TR:
		return 330, nil
	default:
		return 0, fmt.Errorf("unknown script class %q", c)
	}
}

// NewReceiveAddress returns a new address of the class on the network. It only receives: the
// key and the script behind it are thrown away, so its coins can never be spent.
func NewReceiveAddress(class ScriptClass, network common.Network) (string, error) {
	params, err := network.Params()
	if err != nil {
		return "", err
	}

	key, err := btcec.NewPrivateKey()
	if err != nil {
		return "", err
	}

	pubKey := key.PubKey().SerializeCompressed()

	// a script that only the key spends, for the script hash classes
	script, err := txscript.NewScriptBuilder().AddData(pubKey).AddOp(txscript.OP_CHECKSIG).Script()
	if err != nil {
		return "", err
	}

	var addr address.Address

	switch class {
	case ScriptClassP2PKH:
		addr, err = address.NewAddressPubKeyHash(address.Hash160(pubKey), params)
	case ScriptClassP2SH:
		addr, err = address.NewAddressScriptHash(script, params)
	case ScriptClassP2WPKH:
		addr, err = address.NewAddressWitnessPubKeyHash(address.Hash160(pubKey), params)
	case ScriptClassP2WSH:
		hash := sha256.Sum256(script)
		addr, err = address.NewAddressWitnessScriptHash(hash[:], params)
	case ScriptClassP2TR:
		taprootKey, err := wallet.GenerateKey()
		if err != nil {
			return "", err
		}

		return wallet.P2TRAddress(taprootKey.PublicKey(), network)
	default:
		return "", fmt.Errorf("unknown script class %q", class)
	}

	if err != nil {
		return "", fmt.Errorf("%s address: %w", class, err)
	}

	return addr.EncodeAddress(), nil
}
