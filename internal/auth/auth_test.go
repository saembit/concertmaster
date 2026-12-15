package auth

import (
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

func TestPasswordHashAndVerify(t *testing.T) {
	hash, err := HashPassword("correct horse battery staple")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$") {
		t.Fatalf("hash format %s", hash)
	}
	if !VerifyPassword(hash, "correct horse battery staple") {
		t.Fatal("right password refused")
	}
	if VerifyPassword(hash, "correct horse battery stapler") {
		t.Fatal("wrong password accepted")
	}
	other, _ := HashPassword("correct horse battery staple")
	if other == hash {
		t.Fatal("hashes must be salted")
	}
	for _, bad := range []string{"", "$argon2id$v=19$m=1,t=1,p=1$bad", "plain"} {
		if VerifyPassword(bad, "x") {
			t.Fatalf("malformed hash %q verified", bad)
		}
	}
}

func TestCheckPasswordStrength(t *testing.T) {
	if err := CheckPassword("short", 14); err == nil {
		t.Fatal("short password allowed")
	}
	if err := CheckPassword(strings.Repeat("a", 20), 14); err == nil {
		t.Fatal("one repeated character allowed")
	}
	if err := CheckPassword("a long enough passphrase", 14); err != nil {
		t.Fatal(err)
	}
}

func TestTOTPAcceptsEachCodeOnce(t *testing.T) {
	secret, uri, err := NewTOTPSecret("choice404")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(uri, "otpauth://totp/") || !strings.Contains(uri, "choice404") {
		t.Fatalf("uri %s", uri)
	}
	now := time.Date(2026, 12, 15, 12, 0, 10, 0, time.UTC)
	code := codeAt(t, secret, now)
	step, ok := VerifyTOTP(secret, code, now, 0)
	if !ok || step != now.Unix()/30 {
		t.Fatalf("valid code refused, step %d", step)
	}
	// The same code again is a replay
	if _, ok := VerifyTOTP(secret, code, now, step); ok {
		t.Fatal("replayed code accepted")
	}
	// A code from the previous step still works once, for clock drift
	prev := codeAt(t, secret, now.Add(-30*time.Second))
	if _, ok := VerifyTOTP(secret, prev, now, 0); !ok {
		t.Fatal("previous step refused")
	}
	if _, ok := VerifyTOTP(secret, codeAt(t, secret, now.Add(-2*time.Minute)), now, 0); ok {
		t.Fatal("old code accepted")
	}
	if _, ok := VerifyTOTP(secret, "12345", now, 0); ok {
		t.Fatal("short code accepted")
	}
}

func codeAt(t *testing.T, secret string, at time.Time) string {
	t.Helper()
	code, err := totp.GenerateCodeCustom(secret, at, totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
	if err != nil {
		t.Fatal(err)
	}
	return code
}

func TestTokens(t *testing.T) {
	token, hash, err := NewToken(TokenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(token, TokenPrefix) || len(token) < 40 {
		t.Fatalf("token %s", token)
	}
	if HashToken(token) != hash || hash == token {
		t.Fatal("hash mismatch")
	}
	other, _, _ := NewToken(TokenPrefix)
	if other == token {
		t.Fatal("tokens repeat")
	}
}

func TestRolePermissions(t *testing.T) {
	cases := []struct {
		role string
		perm Permission
		want bool
	}{
		{RoleAdmin, PermManagePolicy, true},
		{RoleAdmin, PermManageExemptions, true},
		{RoleStaff, PermCreateSector, true},
		{RoleStaff, PermAssignSector, true},
		{RoleStaff, PermRampDownAny, true},
		{RoleStaff, PermManagePolicy, false},
		{RoleStaff, PermManageUsers, false},
		{RoleMember, PermCreateSector, false},
		{RoleMember, PermViewAllSectors, false},
		{"nonsense", PermViewAllSectors, false},
	}
	for _, c := range cases {
		p := Principal{Login: "x", Role: c.role}
		if got := p.Can(c.perm); got != c.want {
			t.Fatalf("%s can %s = %v, want %v", c.role, c.perm, got, c.want)
		}
	}
	if (Principal{}).Can(PermViewAllSectors) {
		t.Fatal("anonymous principal has permissions")
	}
	if !IsRole(RoleStaff) || IsRole("root") {
		t.Fatal("IsRole wrong")
	}
}

func TestPrincipalContext(t *testing.T) {
	ctx := WithPrincipal(t.Context(), Principal{Login: "a", Role: RoleMember})
	p, ok := FromContext(ctx)
	if !ok || p.Login != "a" {
		t.Fatalf("principal %+v %v", p, ok)
	}
	if _, ok := FromContext(t.Context()); ok {
		t.Fatal("empty context has a principal")
	}
}
