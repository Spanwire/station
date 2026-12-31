package wire

import "fmt"

// Pairing (Spanwire #398, Spanwire ADR 0080) is how `spanwire install` without SPANWIRE_STATION_TOKEN gets its token, in the
// shape of OAuth's device authorization grant (RFC 8628). They are the only requests the wire serves without a
// token: they carry ProtocolHeader, and neither Authorization nor BoundaryHeader.
const (
	PathPairing     = "/station/v1/pairing"      // POST a PairingRequest: a PairingStarted, or 429 with a PairingLimited
	PathPairingPoll = "/station/v1/pairing/poll" // POST a PairingPoll: always 200 with a PairingPollResult
)

// PairingRequest is what the approval page shows of the station, as it reports itself. Spanwire refuses a request
// with any other field whole, so it carries exactly these.
type PairingRequest struct {
	Name     string   `json:"name"` // the station's local name, its --name
	Hostname string   `json:"hostname"`
	OS       string   `json:"os"`
	Version  string   `json:"version"`
	Roots    []string `json:"roots"`
	StartDir string   `json:"startDir"`
	Boundary Boundary `json:"boundary"` // connected or presence: a local station never pairs
}

// PairingStarted is Spanwire's answer to a PairingRequest. DeviceCode is the station's secret: it polls with it and
// shows it to nobody. UserCode (XXXX-XXXX) and the links are for its person.
type PairingStarted struct {
	DeviceCode              string `json:"deviceCode"`
	UserCode                string `json:"userCode"`
	VerificationURI         string `json:"verificationUri"`
	VerificationURIComplete string `json:"verificationUriComplete"`
	ExpiresIn               int    `json:"expiresIn"` // seconds both codes live
	Interval                int    `json:"interval"`  // seconds to wait between polls
}

// PairingLimited is the body of the 429 answer to a PairingRequest, which comes with Retry-After.
type PairingLimited struct {
	Error string `json:"error"`
}

// PairingPoll is the body of a poll.
type PairingPoll struct {
	DeviceCode string `json:"deviceCode"`
}

// What a poll answers.
const (
	PairingPending  = "pending"   // not decided yet: wait Interval seconds
	PairingSlowDown = "slow_down" // polled too soon: Interval is the new, longer wait
	PairingApproved = "approved"  // Token and Name, in this one answer only
	PairingRefused  = "refused"
	PairingExpired  = "expired" // the codes ran out, were used, or never existed
)

// PairingPollResult is every answer to a poll. Token is the station's token once approved: it goes into the
// configuration and nowhere else, so String and GoString leave it out of anything printed or logged.
type PairingPollResult struct {
	Status   string `json:"status"`
	Interval int    `json:"interval,omitempty"`
	Token    string `json:"token,omitempty"`
	Name     string `json:"name,omitempty"` // the station's name in Spanwire, once approved
	// ApprovedBy is who approved, once approved: the station shows it and installs only into the account its person
	// expects, so a code someone else saw (a screen share, a log) can't pair this machine into their account.
	ApprovedBy *PairingApprover `json:"approvedBy,omitempty"`
}

// PairingApprover is the person who approved a pairing, and the organization that owns the station: nil when the
// station is the person's own.
type PairingApprover struct {
	Handle string      `json:"handle"`
	Org    *PairingOrg `json:"org"`
}

// PairingOrg is the organization an approved station belongs to.
type PairingOrg struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (r PairingPollResult) String() string {
	s := fmt.Sprintf("{status:%s interval:%d name:%s", r.Status, r.Interval, r.Name)
	if a := r.ApprovedBy; a != nil {
		s += " approvedBy:@" + a.Handle
		if a.Org != nil {
			s += fmt.Sprintf(" org:%s (%s)", a.Org.Name, a.Org.ID)
		}
	}
	return s + "}"
}

func (r PairingPollResult) GoString() string { return "wire.PairingPollResult" + r.String() }
