package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
)

// Fleet roles, from most to least trusted. Per sector roles (owner, operator, viewer) live in the
// sector config and are checked on top of these
const (
	RoleAdmin  = "admin"
	RoleStaff  = "staff"
	RoleMember = "member"
)

// Roles lists every fleet role, most trusted first
var Roles = []string{RoleAdmin, RoleStaff, RoleMember}

// Permission is one thing a fleet role may do across sectors
type Permission string

// Permissions
const (
	PermManagePolicy     Permission = "policy.manage"
	PermManageUsers      Permission = "users.manage"
	PermManageExemptions Permission = "exemptions.manage"
	PermViewAudit        Permission = "audit.view"
	PermCreateSector     Permission = "sector.create"
	PermAssignSector     Permission = "sector.assign"
	PermViewAllSectors   Permission = "sector.view_all"
	PermRampDownAny      Permission = "sector.rampdown_any"
)

// Map of what each role may do; admin has everything
var rolePerms = map[string]map[Permission]bool{
	RoleAdmin: {
		PermManagePolicy: true, PermManageUsers: true, PermManageExemptions: true, PermViewAudit: true,
		PermCreateSector: true, PermAssignSector: true, PermViewAllSectors: true, PermRampDownAny: true,
	},
	RoleStaff: {
		PermCreateSector: true, PermAssignSector: true, PermViewAllSectors: true, PermRampDownAny: true,
	},
	RoleMember: {},
}

// IsRole reports whether role is a known fleet role
func IsRole(role string) bool {
	_, isKnown := rolePerms[role]
	return isKnown
}

// Principal sources
const (
	SourceGitHub = "github"
	SourceLocal  = "local"
	SourceToken  = "token"
	// SourceStatic is the server's static operator token, which acts as an admin
	SourceStatic = "static"
)

// Principal is who is making a call
type Principal struct {
	Login  string
	Role   string
	Source string
}

// Can reports whether the principal's fleet role grants perm
func (p Principal) Can(perm Permission) bool {
	return rolePerms[p.Role][perm]
}

type principalKey struct{}

// WithPrincipal returns ctx carrying p
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p)
}

// FromContext returns the caller, false when the call carries none
func FromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// Token prefixes, so a leaked token says what it is
const (
	TokenPrefix   = "cm_pat_"
	SessionPrefix = "cm_web_"
	tokenBytes    = 32
)

// NewToken returns a random token with prefix and the hash to store in its place
func NewToken(prefix string) (token, hash string, err error) {
	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", "", fmt.Errorf("token: %w", err)
	}
	token = prefix + base64.RawURLEncoding.EncodeToString(raw)
	return token, HashToken(token), nil
}

// HashToken is how tokens are stored and looked up; tokens are random, so a plain hash is enough
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
