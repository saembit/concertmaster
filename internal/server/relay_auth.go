package server

import (
	"crypto/subtle"
	"net/http"
	"strings"

	"github.com/saembit/concertmaster/internal/relay"
)

// relayAuth lets chairs fetch and push and operators fetch. git sends tokens as Basic auth (any
// user name, the token as password) or, from chairs, as a Bearer header through http.extraHeader
func relayAuth(tokens Tokens, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := presentedToken(r)
		isChair := tokens.Chair == "" || matches(token, tokens.Chair)
		isOperator := tokens.Operator == "" || matches(token, tokens.Operator)
		isAllowed := isChair || (isOperator && !relay.IsPush(r))
		if !isAllowed {
			w.Header().Set("WWW-Authenticate", `Basic realm="concertmaster"`)
			http.Error(w, "missing or invalid token", http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func presentedToken(r *http.Request) string {
	if bearer, isBearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); isBearer {
		return bearer
	}
	if _, password, isBasic := r.BasicAuth(); isBasic {
		return password
	}
	return ""
}

func matches(got, want string) bool {
	return got != "" && subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1
}
