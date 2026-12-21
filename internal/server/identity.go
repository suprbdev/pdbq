package server

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/suprbdev/pdbcore/auth"
	"github.com/suprbdev/pdbcore/pgexec"

	"github.com/suprbdev/pdbq/internal/config"
	"github.com/suprbdev/pdbq/internal/errcode"
)

// Identity is who a request runs as: the database role, the claims exposed
// to row-level security and the transaction-local settings.
type Identity struct {
	// Claims are the verified claims of the credentials.
	Claims map[string]any
	// Role is the database role, "" when requests run as the connection
	// role.
	Role string
	// Settings are the settings of request_settings.headers.
	Settings map[string]string

	authenticated bool
}

// Authenticated reports whether the identity comes from Authenticate, so
// that an empty Role is what the configuration asks for.
func (id Identity) Authenticated() bool { return id.authenticated }

// AuthError is the refusal of a request's credentials.
type AuthError struct {
	// Status is the HTTP status to answer with: 401 or 403.
	Status int
	// Code is the error's extensions.code: auth_required, invalid_token or
	// role_not_allowed.
	Code errcode.Code
	// Challenge is the value of the response's WWW-Authenticate header.
	Challenge string

	err error
}

func (e *AuthError) Error() string { return e.err.Error() }

// Unwrap returns the authenticator's error, which wraps one of
// auth.ErrAuthRequired, auth.ErrInvalidToken and auth.ErrRoleNotAllowed.
func (e *AuthError) Unwrap() error { return e.err }

// Authenticate verifies the credentials of r and returns its identity, or
// an *AuthError when they are refused or name a role that can never be
// assumed. rs says which headers become settings.
func Authenticate(authn *Authenticator, rs config.RequestSettings, r *http.Request) (Identity, error) {
	claims, role, err := authn.Authenticate(r)
	if err == nil && role != "" && !pgexec.ValidRole(role) {
		err = &invalidRoleError{role: role}
	}
	if err != nil {
		status, code := authErrorCode(err)
		return Identity{}, &AuthError{Status: status, Code: code, Challenge: auth.Challenge(err), err: err}
	}
	return Identity{Claims: claims, Role: role, Settings: rs.FromRequest(r), authenticated: true}, nil
}

// invalidRoleError refuses a role that is not a valid name for one.
type invalidRoleError struct{ role string }

func (e *invalidRoleError) Error() string { return fmt.Sprintf("role %q is not allowed", e.role) }
func (e *invalidRoleError) Unwrap() error { return auth.ErrRoleNotAllowed }

// WriteAuthError answers a request that Authenticate refused with err, as
// /graphql does: the status, the WWW-Authenticate challenge and a JSON body
// holding the error. Any error but an *AuthError is answered with 500 and
// its message left out.
func WriteAuthError(w http.ResponseWriter, err error) {
	var ae *AuthError
	if !errors.As(err, &ae) {
		writeError(w, http.StatusInternalServerError, errcode.Internal, "internal error")
		return
	}
	if ae.Challenge != "" {
		w.Header().Set("WWW-Authenticate", ae.Challenge)
	}
	writeError(w, ae.Status, ae.Code, ae.Error())
}
