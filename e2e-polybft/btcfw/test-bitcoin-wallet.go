package btcfw

import (
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/Ethernal-Tech/bitcoin-infrastructure/common"
	"github.com/Ethernal-Tech/bitcoin-infrastructure/wallet"
	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/btcsuite/btcd/psbt/v2"
	"github.com/btcsuite/btcd/txscript/v2"
	"github.com/btcsuite/btcd/wire/v2"
)

// Wallet is the Bitcoin wallet of a test user: one secp256k1 key and its key-path-only (BIP86)
// Taproot address. The key exists only in memory and is meant for regtest.
type Wallet struct {
	key     *btcec.PrivateKey
	network common.Network
	address string
	script  []byte
}

// NewWallet generates a wallet with a random key.
func NewWallet(network common.Network) (*Wallet, error) {
	key, err := btcec.NewPrivateKey()
	if err != nil {
		return nil, fmt.Errorf("generate bitcoin key: %w", err)
	}

	return newWallet(key, network)
}

// NewWalletFromHex builds a wallet from a 32 byte private key in hex.
func NewWalletFromHex(privateKeyHex string, network common.Network) (*Wallet, error) {
	raw, err := hex.DecodeString(privateKeyHex)
	if err != nil {
		return nil, errors.New("invalid bitcoin private key hex")
	}

	if len(raw) != btcec.PrivKeyBytesLen {
		return nil, fmt.Errorf("bitcoin private key must be %d bytes", btcec.PrivKeyBytesLen)
	}

	key, _ := btcec.PrivKeyFromBytes(raw)

	return newWallet(key, network)
}

func newWallet(key *btcec.PrivateKey, network common.Network) (*Wallet, error) {
	outputKey, err := wallet.ParseXOnlyPubKey(schnorr.SerializePubKey(txscript.ComputeTaprootKeyNoScript(key.PubKey())))
	if err != nil {
		return nil, err
	}

	address, err := wallet.P2TRAddress(outputKey, network)
	if err != nil {
		return nil, err
	}

	return &Wallet{key: key, network: network, address: address, script: wallet.P2TRPkScript(outputKey)}, nil
}

// Address returns the Taproot address of the wallet.
func (w *Wallet) Address() string { return w.address }

// PkScript returns the output script of the wallet address.
func (w *Wallet) PkScript() []byte { return append([]byte(nil), w.script...) }

// InternalKey returns the 32 byte x-only internal key (before the Taproot tweak). The sendtx
// builders take it as SenderTaprootKey.
func (w *Wallet) InternalKey() []byte {
	return schnorr.SerializePubKey(w.key.PubKey())
}

// PrivateKeyHex returns the private key in hex. It is secret: never log it.
func (w *Wallet) PrivateKeyHex() string {
	return hex.EncodeToString(w.key.Serialize())
}

// Network returns the network of the address.
func (w *Wallet) Network() common.Network { return w.network }

// SignPSBT signs every input of the packet with the key path of the wallet's Taproot address and
// returns the final transaction. Every input must pay the wallet address, which is what the
// sendtx builders produce for a deposit from this wallet.
func (w *Wallet) SignPSBT(packet *psbt.Packet) (*wire.MsgTx, error) {
	tx := packet.UnsignedTx
	if len(packet.Inputs) != len(tx.TxIn) {
		return nil, errors.New("psbt inputs do not match the transaction")
	}

	prevOuts := make([]*wire.TxOut, len(tx.TxIn))
	fetcher := txscript.NewMultiPrevOutFetcher(nil)

	for i := range tx.TxIn {
		prevOut, err := inputPrevOut(&packet.Inputs[i], tx.TxIn[i].PreviousOutPoint)
		if err != nil {
			return nil, fmt.Errorf("input %d: %w", i, err)
		}

		prevOuts[i] = prevOut

		fetcher.AddPrevOut(tx.TxIn[i].PreviousOutPoint, prevOut)
	}

	sigHashes := txscript.NewTxSigHashes(tx, fetcher)

	for i := range tx.TxIn {
		sig, err := txscript.RawTxInTaprootSignature(
			tx, sigHashes, i, prevOuts[i].Value, prevOuts[i].PkScript, nil, txscript.SigHashDefault, w.key)
		if err != nil {
			return nil, fmt.Errorf("sign input %d: %w", i, err)
		}

		packet.Inputs[i].TaprootKeySpendSig = sig
	}

	if err := psbt.MaybeFinalizeAll(packet); err != nil {
		return nil, fmt.Errorf("finalize psbt: %w", err)
	}

	return psbt.Extract(packet)
}

func inputPrevOut(in *psbt.PInput, outPoint wire.OutPoint) (*wire.TxOut, error) {
	switch {
	case in.WitnessUtxo != nil:
		return in.WitnessUtxo, nil
	case in.NonWitnessUtxo != nil && int(outPoint.Index) < len(in.NonWitnessUtxo.TxOut):
		return in.NonWitnessUtxo.TxOut[outPoint.Index], nil
	default:
		return nil, errors.New("input has no UTXO")
	}
}
