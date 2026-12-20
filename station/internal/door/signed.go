package door

import (
	"fmt"
	"runtime"
)

// TeamID and AppID name the only app the door lets in on macOS: Spanwire's, signed with its Developer ID. Set at
// build time (-ldflags "-X github.com/Spanwire/station/station/internal/door.TeamID=…"); while either is empty the
// door lets nobody in.
var (
	TeamID = ""
	AppID  = ""
)

// Signed accepts only a peer signed with TeamID as AppID.
type Signed struct{ TeamID, AppID string }

// BuiltIn is the check with the Team ID and app identifier this station was built with.
func BuiltIn() Signed { return Signed{TeamID: TeamID, AppID: AppID} }

// requirement is the code requirement a peer must meet, or an error while the Team ID or app identifier is not set.
func (s Signed) requirement() (string, error) {
	if s.TeamID == "" || s.AppID == "" {
		return "", fmt.Errorf("%w: this station was built without Spanwire's Team ID and app identifier", ErrNotSigned)
	}
	return fmt.Sprintf(`anchor apple generic and certificate leaf[subject.OU] = "%s" and identifier "%s"`, s.TeamID, s.AppID), nil
}

// ChecksSignature says whether Verify lets in only a peer whose code signature it checked: on macOS, with the Team ID
// and app identifier set. Only such a peer may approve what a session sends (door protocol 3).
func (s Signed) ChecksSignature() bool {
	return runtime.GOOS == "darwin" && s.TeamID != "" && s.AppID != ""
}
