// Package tree is a tree: a directory that packages are installed in, with
// the registry of a user's trees and the user's signing keys.
//
// The rules are in Design.md of the Rust repository, under Trees.
package tree

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"math/big"
	"time"

	orbital "github.com/platform-engineering-labs/orbital-go"
)

// TransactionID is the id of a transaction: a KSUID that says when to 4 ms.
//
// It is 20 bytes: the seconds since 2014-05-13T16:53:20Z in four, the
// milliseconds of that second divided by 4 in one, and fifteen that are
// random. As text it is 27 characters of base62, and ids sort, as bytes and
// as text, in the order of their times.
//
// The layout is that of the Rust crate svix-ksuid, which the Rust
// implementation uses. No library for Go has it, so it is written here.
type TransactionID [20]byte

const (
	// epoch is the seconds since 1970 at which the time of an id starts.
	epoch = 1_400_000_000
	// textLength is how long an id is as text.
	textLength = 27
	alphabet   = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
)

var sixtyTwo = big.NewInt(62)

func badID(text, why string) error {
	return &orbital.Error{
		Code:    orbital.CodeInvalidTransactionID,
		Message: fmt.Sprintf("invalid transaction id %q: %s", text, why),
	}
}

// NewTransactionIDNow returns the id of a transaction that starts now.
func NewTransactionIDNow() TransactionID {
	var random [15]byte
	if _, err := rand.Read(random[:]); err != nil {
		panic(err)
	}
	id, err := NewTransactionID(time.Now().UnixMilli(), random)
	if err != nil {
		// the clock says a time that an id cannot hold
		panic(err)
	}
	return id
}

// NewTransactionID returns the id for a time, in milliseconds since 1970, and
// fifteen bytes that are random.
//
// It fails with [orbital.CodeInvalidTransactionID] for a time that an id
// cannot hold: before 2014-05-13T16:53:20Z, or after 2150-06-19T23:21:35.999Z.
func NewTransactionID(millis int64, random [15]byte) (TransactionID, error) {
	// rounded towards the earlier second, for a time before 1970
	seconds := millis / 1_000
	if millis%1_000 < 0 {
		seconds--
	}
	seconds -= epoch
	if seconds < 0 || seconds > 1<<32-1 {
		return TransactionID{}, badID(fmt.Sprint(millis), "time is outside the range an id can represent")
	}
	var id TransactionID
	binary.BigEndian.PutUint32(id[:4], uint32(seconds))
	id[4] = byte((millis % 1_000) >> 2)
	copy(id[5:], random[:])
	return id, nil
}

// Millis returns when the transaction started, in milliseconds since 1970, to
// the 4 ms that an id keeps.
func (id TransactionID) Millis() int64 {
	seconds := int64(binary.BigEndian.Uint32(id[:4]))
	return (seconds+epoch)*1_000 + int64(id[4])*4
}

// Time returns when the transaction started.
func (id TransactionID) Time() time.Time { return time.UnixMilli(id.Millis()).UTC() }

// Random returns the fifteen bytes that are random.
func (id TransactionID) Random() [15]byte { return [15]byte(id[5:]) }

// String writes the id as 27 characters of base62.
func (id TransactionID) String() string {
	text := [textLength]byte{}
	value, digit := new(big.Int).SetBytes(id[:]), new(big.Int)
	for index := textLength - 1; index >= 0; index-- {
		value.QuoRem(value, sixtyTwo, digit)
		text[index] = alphabet[digit.Int64()]
	}
	return string(text[:])
}

// ParseTransactionID reads an id from its text.
func ParseTransactionID(text string) (TransactionID, error) {
	if len(text) != textLength {
		return TransactionID{}, badID(text, "must be 27 characters")
	}
	value := new(big.Int)
	for index := 0; index < textLength; index++ {
		var digit int64
		switch c := text[index]; {
		case c >= '0' && c <= '9':
			digit = int64(c - '0')
		case c >= 'A' && c <= 'Z':
			digit = int64(c-'A') + 10
		case c >= 'a' && c <= 'z':
			digit = int64(c-'a') + 36
		default:
			return TransactionID{}, badID(text, "must contain only ASCII letters and digits")
		}
		value.Mul(value, sixtyTwo).Add(value, big.NewInt(digit))
	}
	if value.BitLen() > 160 {
		return TransactionID{}, badID(text, "value exceeds the largest possible id")
	}
	var id TransactionID
	value.FillBytes(id[:])
	// the fifth byte is a count of 4 ms in a second
	if id[4] > 249 {
		return TransactionID{}, badID(text, "its time field is out of range")
	}
	return id, nil
}
