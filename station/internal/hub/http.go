package hub

import (
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"

	"github.com/Spanwire/station/station/internal/config"
)

// defaultHTTP follows no redirect: the token goes only to the URL the station was installed with,
// and a redirect shows up as an error saying where Spanwire tried to send it.
var defaultHTTP = &http.Client{
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// LocalNetworkHTTP is the client for a Spanwire reached over plain http with --allow-http. Every connection is
// checked when it is made, after DNS: an address that is not on the local network (config.LocalIP) is refused
// before a byte is sent, so a host name that starts resolving elsewhere never gets the token in clear.
// No proxy is used, since a proxy would carry the token beyond the local network.
func LocalNetworkHTTP() *http.Client {
	dialer := &net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second, Control: refuseNonLocal}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:               nil,
			DialContext:         dialer.DialContext,
			TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout:     90 * time.Second,
		},
		CheckRedirect: defaultHTTP.CheckRedirect,
	}
}

func refuseNonLocal(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("refusing to connect to %q", address)
	}
	if err := config.LocalIP(ip); err != nil {
		return fmt.Errorf("refusing to send the station token unencrypted: %w", err)
	}
	return nil
}
