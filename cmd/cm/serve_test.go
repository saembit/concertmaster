package main

import (
	"testing"

	"github.com/saembit/concertmaster/internal/server"
)

func TestCheckExposure(t *testing.T) {
	open := server.Tokens{}
	closed := server.Tokens{Operator: "a", Chair: "b"}
	cases := []struct {
		listen  string
		tokens  server.Tokens
		isAllow bool
	}{
		{"127.0.0.1:7600", open, true},
		{"localhost:7600", open, true},
		{"[::1]:7600", open, true},
		{"0.0.0.0:7600", open, false},
		{"10.0.0.5:7600", open, false},
		{"0.0.0.0:7600", closed, true},
	}
	for _, tc := range cases {
		err := checkExposure(tc.listen, tc.tokens)
		if (err == nil) != tc.isAllow {
			t.Errorf("%s with tokens=%v: err = %v", tc.listen, !tc.tokens.IsOpen(), err)
		}
	}
}
