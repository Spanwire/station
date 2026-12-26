package wire

// The set-up call, Spanwire/spanwire#483: an install that takes a set-up key from its
// environment gets its own station and token from the hub, with nobody at a page. The
// request carries an install secret that proves the station is its own, a name for the
// station, and the installation the station is installing; the answer carries the token.
//
// The hub answers: 200 with the station (status added the first time, renewed when the
// same secret comes again, also after a lost answer); 401 when the set-up key adds no
// station; 409 when the name is taken and this machine can't prove it is its own; 429
// with Retry-After when the hub's limits are met. The 401, 409 and 429 bodies carry the
// hub's error text, which the station shows as it is.

// PathSetUp is the path of the set-up call on the hub's base URL.
const PathSetUp = "/station/v1/set-up"

// SetUpRequest is what a station asks for in its set-up call: exactly these fields, no
// others — the hub refuses the whole request when anything else is in it.
type SetUpRequest struct {
	// InstallSecret proves this station is its own: swinst_ followed by random bytes,
	// the hub keeps only a hash of it. The same secret again gets the same station a
	// new token, which is how a lost answer is retried safely.
	InstallSecret string `json:"installSecret"`
	// StationName names the station in Spanwire: 1 to 64 characters, without control
	// or format characters.
	StationName string `json:"stationName"`
	// Name is the installation's name on the machine, "default" for the default one.
	Name string `json:"name"`
	// StartDir is the directory the installation was started in.
	StartDir string `json:"startDir"`
}

// SetUpResult is the hub's answer to a set-up call.
type SetUpResult struct {
	// Status is "added" for a new station, "renewed" for one the same secret already
	// proved before.
	Status string `json:"status"`
	// Token is the station's new token; the station stores it as it stores any token.
	Token string `json:"token"`
	// Name is the station's name in Spanwire.
	Name string `json:"name"`
}

// The two statuses the hub answers with.
const (
	SetUpAdded   = "added"
	SetUpRenewed = "renewed"
)

// SetUpRefused is the hub's answer body when the set-up key adds no station (401) or
// the name is taken (409): the hub's error text, which the station shows as it is.
type SetUpRefused struct {
	Error string `json:"error"`
}
