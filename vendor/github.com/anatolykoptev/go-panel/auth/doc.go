// Package auth is the operator sign-in layer of a go-panel admin: it verifies a
// session cookie, serves the login and logout pages, and wraps routes with
// Require (a redirect to login, or 401 for htmx).
//
// Start with one of two constructors and pass the result as resource.Config.Auth:
//
//   - NewHMACAuth(HMACConfig{Username, Password, HMACKey, ...}) — one operator,
//     a stateless HMAC cookie. No roles, no profile block.
//   - NewBcryptTOTPAuth(BcryptConfig{Store, HMACKey, ...}) — many operators on an
//     AccountStore (PgxAccountStore over the panel_accounts table; SeedAccount
//     creates the first one), with roles, a live revocation recheck on every
//     request, an optional login RateLimiter (NewMemoryLimiter in process, or a
//     Redis limiter), and TOTP.
//
// TOTP is wired, not planned. When the Store also implements TOTPStore (and
// BcryptConfig carries a 32-byte TOTPEncryptionKey, a RateLimiter and a TOTPRate),
// an account with TOTPEnabled is asked for its code after the password (the
// shell MFA page), recovery codes are accepted, and secrets are stored encrypted
// (AES-256-GCM). Operators enroll, disable and rotate recovery codes themselves
// through resource.MountTOTPEnrollment, linked from the Security settings page
// (Panel.MountSettings).
//
// Roles: BcryptTOTPAuth implements resource.RoleAuthenticator (RequireRole,
// HasRole), so Resource.RequiredRole, PageSpec.RequiredRole and
// ActionSpec.RequiredRole work; RoleOwner passes every gate. HMACAuth has no
// roles, and a role-gated resource on a panel using it panics at Register.
//
// Password change and "sign out everywhere else" live in password.go
// (ChangePassword, RevokeOtherSessions, MinPasswordLength, MaxPasswordBytes) and
// are driven by the settings area; they need a store implementing EpochStore.
//
// Session cookie format, v1-to-v2 break and a usage example are in the package
// comment of auth.go.
package auth
