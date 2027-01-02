package iceroot

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestParseNodeTransactionRefusesAnswerWithNoTransaction(t *testing.T) {
	for _, in := range []string{`{}`, `null`, `{"foo":1}`, `{"transaction":null}`, `{"transaction":{}}`, `{"transaction_identifier":{"hash":""}}`} {
		_, err := ParseNodeTransaction(json.RawMessage(in))
		var sdkErr *Error
		if !errors.As(err, &sdkErr) || sdkErr.Code != "BadResponse" {
			t.Errorf("ParseNodeTransaction(%s) error = %v, want BadResponse", in, err)
		}
	}
}

func TestParseNodeTransactionAcceptsIdentifiedTransaction(t *testing.T) {
	const hash = "ab5de93e311dd1430b1c69616b8b693028ba985dcfaef649f9a8071256f3c378"
	for _, in := range []string{
		`{"transaction_identifier":{"hash":"` + hash + `"}}`,
		`{"transaction":{"transaction_identifier":{"hash":"` + hash + `"}}}`,
	} {
		tx, err := ParseNodeTransaction(json.RawMessage(in))
		if err != nil {
			t.Fatalf("ParseNodeTransaction(%s): %v", in, err)
		}
		if tx.TransactionIdentifier.Hash != hash {
			t.Errorf("ParseNodeTransaction(%s) hash = %q, want %q", in, tx.TransactionIdentifier.Hash, hash)
		}
	}
}
