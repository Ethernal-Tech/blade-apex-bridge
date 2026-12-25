package tempofw

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/0xPolygon/polygon-edge/crypto"
	"github.com/0xPolygon/polygon-edge/txrelayer"
	"github.com/0xPolygon/polygon-edge/types"
	"github.com/Ethernal-Tech/ethgo"
	"github.com/Ethernal-Tech/ethgo/abi"
)

// PolicyType is the TIP-403 policy type
type PolicyType uint8

const (
	PolicyTypeWhitelist PolicyType = 0
	PolicyTypeBlacklist PolicyType = 1

	// RejectAllSendersPolicyID is the built-in TIP-403 policy that rejects everyone
	RejectAllSendersPolicyID uint64 = 0
	// AllowAllPolicyID is the built-in TIP-403 policy that allows everyone
	AllowAllPolicyID uint64 = 1

	receiptTimeout = time.Minute
)

var (
	createPolicyWithAccountsMethod = abi.MustNewMethod(
		"function createPolicyWithAccounts(address admin, uint8 policyType, address[] accounts) " +
			"returns (uint64 policyId)")
	createCompoundPolicyMethod = abi.MustNewMethod(
		"function createCompoundPolicy(uint64 senderPolicyId, uint64 recipientPolicyId, " +
			"uint64 mintRecipientPolicyId) returns (uint64 policyId)")
	modifyPolicyBlacklistMethod = abi.MustNewMethod(
		"function modifyPolicyBlacklist(uint64 policyId, address account, bool restricted)")
	setReceivePolicyMethod = abi.MustNewMethod(
		"function setReceivePolicy(uint64 senderPolicyId, uint64 tokenFilterId, address recoveryAuthority)")
	createTokenMethod = abi.MustNewMethod(
		"function createToken(string name, string symbol, string currency, address quoteToken, " +
			"address admin, bytes32 salt) returns (address token)")
	grantRoleMethod              = abi.MustNewMethod("function grantRole(bytes32 role, address account)")
	mintMethod                   = abi.MustNewMethod("function mint(address to, uint256 amount)")
	changeTransferPolicyIDMethod = abi.MustNewMethod("function changeTransferPolicyId(uint64 newPolicyId)")
	approveMethod                = abi.MustNewMethod("function approve(address spender, uint256 amount)")
	transferMethod               = abi.MustNewMethod("function transfer(address to, uint256 amount) returns (bool)")
	transferFromMethod           = abi.MustNewMethod(
		"function transferFrom(address from, address to, uint256 amount) returns (bool)")
	balanceOfMethod = abi.MustNewMethod("function balanceOf(address account) view returns (uint256)")

	issuerRole = [32]byte(crypto.Keccak256([]byte("ISSUER_ROLE")))
)

// Policies creates TIP-403 policies and TIP-20 tokens on a Tempo node and sends calls to its contracts.
// Every call is sent and mined before it returns, so the IDs and addresses it returns are ready to use.
type Policies struct {
	relayer txrelayer.TxRelayer
}

func NewPolicies(rpcURL string) (*Policies, error) {
	relayer, err := txrelayer.NewTxRelayer(
		txrelayer.WithIPAddress(rpcURL),
		txrelayer.WithReceiptsTimeout(receiptTimeout),
		txrelayer.WithEstimateGasFallback(),
	)
	if err != nil {
		return nil, err
	}

	return &Policies{relayer: relayer}, nil
}

// CreatePolicy creates a whitelist or blacklist policy administered by admin
func (p *Policies) CreatePolicy(
	admin *crypto.ECDSAKey, policyType PolicyType, accounts ...types.Address,
) (uint64, error) {
	if accounts == nil {
		accounts = []types.Address{}
	}

	return p.sendForPolicyID(admin, createPolicyWithAccountsMethod,
		[]interface{}{admin.Address(), uint8(policyType), accounts})
}

// CreateCompoundPolicy combines a sender, a recipient and a mint recipient policy
func (p *Policies) CreateCompoundPolicy(
	admin *crypto.ECDSAKey, senderPolicyID, recipientPolicyID, mintRecipientPolicyID uint64,
) (uint64, error) {
	return p.sendForPolicyID(admin, createCompoundPolicyMethod,
		[]interface{}{senderPolicyID, recipientPolicyID, mintRecipientPolicyID})
}

// SetBlacklisted adds the account to or removes it from a blacklist policy
func (p *Policies) SetBlacklisted(
	admin *crypto.ECDSAKey, policyID uint64, account types.Address, restricted bool,
) error {
	return p.send(admin, TIP403RegistryAddress, modifyPolicyBlacklistMethod,
		[]interface{}{policyID, account, restricted})
}

// SetReceivePolicy sets the receive policy of the receiver: transfers from senders the sender policy
// rejects, or of tokens the token filter rejects, are held instead of credited
func (p *Policies) SetReceivePolicy(
	receiver *crypto.ECDSAKey, senderPolicyID, tokenFilterID uint64, recoveryAuthority types.Address,
) error {
	return p.send(receiver, TIP403RegistryAddress, setReceivePolicyMethod,
		[]interface{}{senderPolicyID, tokenFilterID, recoveryAuthority})
}

// CreateToken creates a USD TIP-20 token administered by admin, who may also mint it
func (p *Policies) CreateToken(admin *crypto.ECDSAKey, name, symbol string) (types.Address, error) {
	var salt [32]byte
	if _, err := rand.Read(salt[:]); err != nil {
		return types.ZeroAddress, err
	}

	args := []interface{}{name, symbol, "USD", PathUSDAddress, admin.Address(), salt}

	out, err := p.call(admin.Address(), TIP20FactoryAddress, createTokenMethod, args)
	if err != nil {
		return types.ZeroAddress, err
	}

	tokenAddr, ok := out["token"].(ethgo.Address)
	if !ok {
		return types.ZeroAddress, fmt.Errorf("unexpected createToken output: %v", out)
	}

	token := types.Address(tokenAddr)

	if err := p.send(admin, TIP20FactoryAddress, createTokenMethod, args); err != nil {
		return types.ZeroAddress, err
	}

	if err := p.send(admin, token, grantRoleMethod, []interface{}{issuerRole, admin.Address()}); err != nil {
		return types.ZeroAddress, err
	}

	return token, nil
}

// Mint mints a token created by CreateToken
func (p *Policies) Mint(admin *crypto.ECDSAKey, token, to types.Address, amount *big.Int) error {
	return p.send(admin, token, mintMethod, []interface{}{to, amount})
}

// SetTransferPolicy sets the TIP-403 transfer policy of a token created by CreateToken
func (p *Policies) SetTransferPolicy(admin *crypto.ECDSAKey, token types.Address, policyID uint64) error {
	return p.send(admin, token, changeTransferPolicyIDMethod, []interface{}{policyID})
}

// Approve lets the spender transfer amount of the token from the owner
func (p *Policies) Approve(owner *crypto.ECDSAKey, token, spender types.Address, amount *big.Int) error {
	return p.send(owner, token, approveMethod, []interface{}{spender, amount})
}

// Transfer sends amount of the token from the owner to the receiver
func (p *Policies) Transfer(owner *crypto.ECDSAKey, token, to types.Address, amount *big.Int) error {
	return p.send(owner, token, transferMethod, []interface{}{to, amount})
}

// Drain moves the owner's whole balance of the token to the collector. The owner pays only for the
// approval; the collector pays the transfer, so the owner is left with none of the token.
func (p *Policies) Drain(owner, collector *crypto.ECDSAKey, token types.Address) error {
	maxAmount := new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))

	if err := p.Approve(owner, token, collector.Address(), maxAmount); err != nil {
		return err
	}

	out, err := p.call(owner.Address(), token, balanceOfMethod, []interface{}{owner.Address()})
	if err != nil {
		return err
	}

	balance, ok := out["0"].(*big.Int)
	if !ok {
		return fmt.Errorf("unexpected balanceOf output: %v", out)
	}

	return p.send(collector, token, transferFromMethod, []interface{}{owner.Address(), collector.Address(), balance})
}

// Send sends a call of method to the contract and returns the hash of the mined transaction.
// A reverted transaction is an error.
func (p *Policies) Send(
	key *crypto.ECDSAKey, to types.Address, method *abi.Method, args []interface{},
) (string, error) {
	input, err := method.Encode(args)
	if err != nil {
		return "", fmt.Errorf("encode %s: %w", method.Name, err)
	}

	receipt, err := p.relayer.SendTransaction(types.NewTx(types.NewLegacyTx(
		types.WithFrom(key.Address()),
		types.WithTo(&to),
		types.WithInput(input),
	)), key)
	if err != nil {
		return "", fmt.Errorf("send %s: %w", method.Name, err)
	}

	if receipt.Status != uint64(types.ReceiptSuccess) {
		return "", errors.New(method.Name + " failed: tx " + receipt.TransactionHash.String())
	}

	return receipt.TransactionHash.String(), nil
}

// sendForPolicyID reads the policy ID the registry will assign, then creates the policy.
// Policy IDs are sequential, so this holds while nobody else creates policies in between.
func (p *Policies) sendForPolicyID(admin *crypto.ECDSAKey, method *abi.Method, args []interface{}) (uint64, error) {
	out, err := p.call(admin.Address(), TIP403RegistryAddress, method, args)
	if err != nil {
		return 0, err
	}

	policyID, ok := out["policyId"].(uint64)
	if !ok {
		return 0, fmt.Errorf("unexpected %s output: %v", method.Name, out)
	}

	return policyID, p.send(admin, TIP403RegistryAddress, method, args)
}

func (p *Policies) call(
	from, to types.Address, method *abi.Method, args []interface{},
) (map[string]interface{}, error) {
	input, err := method.Encode(args)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", method.Name, err)
	}

	outHex, err := p.relayer.Call(from, to, input)
	if err != nil {
		return nil, fmt.Errorf("call %s: %w", method.Name, err)
	}

	out, err := hex.DecodeString(strings.TrimPrefix(outHex, "0x"))
	if err != nil {
		return nil, err
	}

	return method.Decode(out)
}

func (p *Policies) send(key *crypto.ECDSAKey, to types.Address, method *abi.Method, args []interface{}) error {
	_, err := p.Send(key, to, method, args)

	return err
}
