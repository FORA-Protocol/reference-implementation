package signup

import "errors"

// ErrSlugExhausted means the registry could not mint a free subdomain after several
// attempts — every candidate collided with an existing one. It is an internal fault
// (a 500), not a caller error; in practice it never fires, because an 8-character
// random slug space does not fill.
var ErrSlugExhausted = errors.New("signup: could not mint a free subdomain")

// ErrAddressUnavailable means the new agent's address did not serve its key
// directory within the wait (AddressAwaiter).
var ErrAddressUnavailable = errors.New("signup: the agent's address does not serve its key directory yet")

// ErrEmailUnverified means the login provider has not confirmed the developer's
// email address: the ID token's email_verified claim is false or absent. Sign-up
// refuses such a sign-in before it reads or writes anything: a new developer gets
// no account, key or card, and a returning developer's are left as they are. The
// person confirms the address with the provider and signs in again.
var ErrEmailUnverified = errors.New("signup: the login provider has not confirmed the email address")
