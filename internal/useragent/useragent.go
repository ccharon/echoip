// Package useragent parses the User-Agent header of HTTP clients.
package useragent

import (
	"strings"
)

// UserAgent is a parsed User-Agent header. RawValue keeps the header as sent.
type UserAgent struct {
	Product  string `json:"product,omitempty"`
	Version  string `json:"version,omitempty"`
	Comment  string `json:"comment,omitempty"`
	RawValue string `json:"raw_value,omitempty"`
}

// Parse splits a User-Agent header into product, version and comment. It
// covers the shapes CLI clients send, not the full grammar of the header.
func Parse(s string) UserAgent {
	var version, comment string
	product, rest, found := strings.Cut(s, "/")
	if found {
		// What follows the slash is the version when it starts with a digit,
		// and a comment otherwise.
		if len(rest) > 0 && rest[0] >= '0' && rest[0] <= '9' {
			version, comment, _ = strings.Cut(rest, " ")
		} else {
			comment = rest
		}
	} else {
		product, comment, _ = strings.Cut(s, " ")
	}
	return UserAgent{
		Product:  product,
		Version:  version,
		Comment:  comment,
		RawValue: s,
	}
}
