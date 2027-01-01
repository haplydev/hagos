package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ticket says what a hub may answer: one event of its user. It is signed,
// so Connect does not have to remember the event.
type ticket struct {
	Event  string `json:"e"`
	User   int64  `json:"u"`
	Repo   string `json:"r"` // owner/name, when it was asked
	place         // where it is, also when the repo is renamed
	At     int64  `json:"a"` // when it was asked
	Node   string `json:"n"` // gets the reactions
	Thread string `json:"t"` // the issue or PR, gets the comments
	Until  int64  `json:"x"`
}

var errTicket = errors.New("the ticket is not valid, or too old")

func (t ticket) sign(key []byte) string {
	data, _ := json.Marshal(t)
	body := base64.RawURLEncoding.EncodeToString(data)
	return body + "." + base64.RawURLEncoding.EncodeToString(ticketMAC(key, body))
}

func ticketMAC(key []byte, body string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(body))
	return mac.Sum(nil)
}

// readTicket reads a ticket that must belong to user.
func readTicket(key []byte, s string, user int64, now time.Time) (ticket, error) {
	var t ticket
	body, sig, _ := strings.Cut(s, ".")
	got, err := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || !hmac.Equal(got, ticketMAC(key, body)) {
		return t, errTicket
	}
	data, err := base64.RawURLEncoding.DecodeString(body)
	if err != nil || json.Unmarshal(data, &t) != nil || t.User != user || now.Unix() >= t.Until {
		return ticket{}, errTicket
	}
	return t, nil
}
