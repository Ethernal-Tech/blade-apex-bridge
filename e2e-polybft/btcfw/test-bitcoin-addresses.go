package btcfw

import (
	"errors"
	"fmt"
	"math/big"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
)

// BridgeScripts are the two validator-controlled scripts of a Bitcoin chain, built the way the
// batcher builds them (apex-bridge bitcoin.DeriveBridgeScripts):
//
//   - Bridge is multi_a(k, payment keys), the bridging address that holds the bridged coins;
//   - Fee is multi_a(k, fee keys), the fee address that pays the network fees.
//
// Both use the quorum k = wallet.Threshold(n).
type BridgeScripts struct {
	Bridge *wallet.MultiATaprootScript
	Fee    *wallet.MultiATaprootScript
}

// ValidatorKeys are the x-only keys one validator registered for a Bitcoin chain: Key[0] is the
// payment (multisig) key and Key[1] the fee key.
type ValidatorKeys struct {
	Payment wallet.XOnlyPubKey
	Fee     wallet.XOnlyPubKey
}

// ValidatorKeysFromChainData converts the uint256 key slots of ValidatorChainData, as read from the
// Bridge contract, to Bitcoin keys. Key[2] and Key[3] are unused on Bitcoin and must be zero.
func ValidatorKeysFromChainData(key [4]*big.Int) (ValidatorKeys, error) {
	if isSet(key[2]) || isSet(key[3]) {
		return ValidatorKeys{}, errors.New("key[2] and key[3] must be zero on a Bitcoin chain")
	}

	payment, err := keyFromBigInt(key[0])
	if err != nil {
		return ValidatorKeys{}, fmt.Errorf("payment key: %w", err)
	}

	fee, err := keyFromBigInt(key[1])
	if err != nil {
		return ValidatorKeys{}, fmt.Errorf("fee key: %w", err)
	}

	return ValidatorKeys{Payment: payment, Fee: fee}, nil
}

// DeriveBridgeScripts builds the bridging and the fee script from the registered validator keys.
// The order of the validators does not matter, the library sorts the keys.
func DeriveBridgeScripts(validators []ValidatorKeys) (*BridgeScripts, error) {
	if len(validators) == 0 {
		return nil, errors.New("no validators registered for the chain")
	}

	paymentKeys := make([]wallet.XOnlyPubKey, 0, len(validators))
	feeKeys := make([]wallet.XOnlyPubKey, 0, len(validators))

	for _, v := range validators {
		paymentKeys = append(paymentKeys, v.Payment)
		feeKeys = append(feeKeys, v.Fee)
	}

	bridge, err := wallet.NewBridgeMultiATaprootScript(paymentKeys)
	if err != nil {
		return nil, fmt.Errorf("bridging script: %w", err)
	}

	fee, err := wallet.NewBridgeMultiATaprootScript(feeKeys)
	if err != nil {
		return nil, fmt.Errorf("fee script: %w", err)
	}

	// a key in both scripts would let one compromised key sign for both addresses
	for _, k := range paymentKeys {
		if fee.KeyIndex(k) >= 0 {
			return nil, errors.New("a payment key is also a fee key")
		}
	}

	return &BridgeScripts{Bridge: bridge, Fee: fee}, nil
}

// Addresses returns the bech32m bridging and fee address on the network.
func (s *BridgeScripts) Addresses(network common.Network) (bridge, fee string, err error) {
	if bridge, err = s.Bridge.Address(network); err != nil {
		return "", "", fmt.Errorf("bridging address: %w", err)
	}

	if fee, err = s.Fee.Address(network); err != nil {
		return "", "", fmt.Errorf("fee address: %w", err)
	}

	return bridge, fee, nil
}

func isSet(v *big.Int) bool {
	return v != nil && v.Sign() != 0
}

// keyFromBigInt turns a contract key (a uint256 that holds the 32 bytes of the x-only key) back
// into the key, with its leading zero bytes.
func keyFromBigInt(v *big.Int) (wallet.XOnlyPubKey, error) {
	if v == nil || v.Sign() <= 0 || v.BitLen() > 8*wallet.XOnlyPubKeySize {
		return wallet.XOnlyPubKey{}, errors.New("not a 32 byte key")
	}

	return wallet.ParseXOnlyPubKey(v.FillBytes(make([]byte, wallet.XOnlyPubKeySize)))
}
