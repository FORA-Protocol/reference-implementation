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
