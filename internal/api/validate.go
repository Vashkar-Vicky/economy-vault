package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
)

// Limits applied at the boundary. Money is integer coins; these bounds keep a
// single operation well clear of int64/BIGINT overflow even after many credits.
const (
	maxBodyBytes = 16 << 10 // 16 KiB request bodies
	maxAmount    = 1_000_000_000_000
	maxIDLen     = 128
	maxPlayerLen = 64
	maxKeyLen    = 255
	maxReasonLen = 255
)

// Identifiers are restricted to an unambiguous, URL/log-safe charset.
var (
	idRe  = regexp.MustCompile(`^[A-Za-z0-9_.:-]+$`)
	keyRe = regexp.MustCompile(`^[A-Za-z0-9_.:\-]+$`)
)

// badRequest is a boundary validation failure (HTTP 400).
type badRequest struct{ msg string }

func (e *badRequest) Error() string { return e.msg }

func errf(format string, a ...any) *badRequest { return &badRequest{msg: fmt.Sprintf(format, a...)} }

// decodeStrict unmarshals JSON rejecting unknown fields, trailing data, and
// (because the targets use int64) any non-integer or overflowing number.
func decodeStrict(data []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return errf("malformed JSON: %v", err)
	}
	if dec.More() {
		return errf("unexpected trailing data after JSON body")
	}
	return nil
}

func validateID(kind, v string, max int) error {
	switch {
	case v == "":
		return errf("%s is required", kind)
	case len(v) > max:
		return errf("%s exceeds %d characters", kind, max)
	case !idRe.MatchString(v):
		return errf("%s contains invalid characters", kind)
	}
	return nil
}

func validateAmount(field string, v int64) error {
	switch {
	case v <= 0:
		return errf("%s must be a positive integer", field)
	case v > maxAmount:
		return errf("%s exceeds the maximum of %d", field, maxAmount)
	}
	return nil
}

func validateKey(v string) error {
	switch {
	case v == "":
		return errf("Idempotency-Key header is required")
	case len(v) > maxKeyLen:
		return errf("Idempotency-Key exceeds %d characters", maxKeyLen)
	case !keyRe.MatchString(v):
		return errf("Idempotency-Key contains invalid characters")
	}
	return nil
}

func validateReason(v string) error {
	switch {
	case v == "":
		return errf("reason is required")
	case len(v) > maxReasonLen:
		return errf("reason exceeds %d characters", maxReasonLen)
	}
	return nil
}
