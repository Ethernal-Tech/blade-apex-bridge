package cardanofw

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"

	"go.etcd.io/bbolt"
)

const (
	relayerLogFileName      = "relayer.log"
	bitcoinSubmissionBucket = "bitcoinSubmission"
	relayerDBTimeout        = 10 * time.Second
)

// BitcoinSubmission is what the relayer has stored of the Bitcoin batch it submitted last.
type BitcoinSubmission struct {
	BatchID uint64 `json:"batchId"`
	TxID    string `json:"txId"`
	// HSubmit is the height at which the batch was accepted. The boost and the cancel count from it.
	HSubmit int64 `json:"hSubmit"`
	// RawTx and CancelRawTx are the signed batch and the signed transaction that cancels it.
	RawTx       []byte `json:"rawTx"`
	CancelRawTx []byte `json:"cancelRawTx"`
}

func (a *ApexSystem) relayerValidator() (*TestApexValidator, error) {
	for _, validator := range a.validators {
		if validator.ID == RunRelayerOnValidatorID {
			return validator, nil
		}
	}

	return nil, errors.New("no validator runs the relayer")
}

// GetRelayerLog returns what the relayer has logged so far.
func (a *ApexSystem) GetRelayerLog() (string, error) {
	validator, err := a.relayerValidator()
	if err != nil {
		return "", err
	}

	content, err := os.ReadFile(filepath.Join(validator.dataDirPath, BridgingLogsDir, relayerLogFileName))

	return string(content), err
}

// GetBitcoinSubmitHeight returns the height at which the relayer submitted the batch transaction, and
// false while it has not logged it.
func (a *ApexSystem) GetBitcoinSubmitHeight(txid string) (int64, bool, error) {
	content, err := a.GetRelayerLog()
	if err != nil {
		return 0, false, err
	}

	match := regexp.MustCompile(`tx submitted: .*txid=` + regexp.QuoteMeta(txid) + ` hSubmit=(\d+)`).
		FindStringSubmatch(content)
	if match == nil {
		return 0, false, nil
	}

	height, err := strconv.ParseInt(match[1], 10, 64)

	return height, err == nil, err
}

// ReadBitcoinSubmission reads the last submission from the database of the relayer. The relayer must be
// stopped, because it holds the lock of the file.
func (a *ApexSystem) ReadBitcoinSubmission() (*BitcoinSubmission, error) {
	validator, err := a.relayerValidator()
	if err != nil {
		return nil, err
	}

	db, err := bbolt.Open(
		filepath.Join(validator.dataDirPath, BridgingDBsDir, "relayer", ChainIDBitcoin+"_bitcoin_relayer.db"),
		0o600, &bbolt.Options{Timeout: relayerDBTimeout, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("open the relayer database: %w", err)
	}

	defer db.Close()

	submission := new(BitcoinSubmission)

	return submission, db.View(func(tx *bbolt.Tx) error {
		bucket := tx.Bucket([]byte(bitcoinSubmissionBucket))
		if bucket == nil {
			return errors.New("the relayer database has no submissions")
		}

		raw := bucket.Get([]byte(ChainIDBitcoin))
		if raw == nil {
			return errors.New("the relayer has submitted no batch")
		}

		return json.Unmarshal(raw, submission)
	})
}
