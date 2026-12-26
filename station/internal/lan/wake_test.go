package lan

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/Spanwire/station/station/internal/wire"
)

const asleep = "00:00:5e:00:53:02"

// sent records a packet instead of sending it.
type sent struct {
	from, to netip.AddrPort
	packet   []byte
}

// waker is a station in the network n that records what it would send.
func waker(n *wire.Network) (Waker, *[]sent) {
	var out []sent
	return Waker{
		Network: func(context.Context) *wire.Network { return n },
		Send: func(_ context.Context, from, to netip.AddrPort, packet []byte) error {
			out = append(out, sent{from, to, packet})
			return nil
		},
	}, &out
}

func TestWakeSendsTheMagicPacketInItsOwnNetwork(t *testing.T) {
	w, out := waker(home())
	if err := w.Wake(context.Background(), wire.WakePeerArgs{MAC: asleep, Broadcast: "192.0.2.255"}); err != nil {
		t.Fatal(err)
	}
	if len(*out) != 1 {
		t.Fatalf("%d packets", len(*out))
	}
	s := (*out)[0]
	if s.from.String() != "192.0.2.10:0" || s.to.String() != "192.0.2.255:9" {
		t.Errorf("from %s to %s", s.from, s.to)
	}
	if len(s.packet) != 102 || !bytes.Equal(s.packet[:6], bytes.Repeat([]byte{0xff}, 6)) || !bytes.Equal(s.packet[6:], bytes.Repeat(hw(asleep), 16)) {
		t.Errorf("packet %x", s.packet)
	}
}

func TestWakeRefusesEverythingElse(t *testing.T) {
	for what, c := range map[string]struct {
		network *wire.Network
		args    wire.WakePeerArgs
	}{
		"another network":   {home(), wire.WakePeerArgs{MAC: asleep, Broadcast: "198.51.100.255"}},
		"everywhere":        {home(), wire.WakePeerArgs{MAC: asleep, Broadcast: "255.255.255.255"}},
		"one machine":       {home(), wire.WakePeerArgs{MAC: asleep, Broadcast: "192.0.2.20"}},
		"no address":        {home(), wire.WakePeerArgs{MAC: asleep}},
		"a host name":       {home(), wire.WakePeerArgs{MAC: asleep, Broadcast: "example.com"}},
		"a group's MAC":     {home(), wire.WakePeerArgs{MAC: "01:00:5e:00:53:02", Broadcast: "192.0.2.255"}},
		"a MAC of zeros":    {home(), wire.WakePeerArgs{MAC: "00:00:00:00:00:00", Broadcast: "192.0.2.255"}},
		"a longer MAC":      {home(), wire.WakePeerArgs{MAC: "00:00:5e:00:53:02:00:01", Broadcast: "192.0.2.255"}},
		"no network at all": {nil, wire.WakePeerArgs{MAC: asleep, Broadcast: "192.0.2.255"}},
	} {
		w, out := waker(c.network)
		if err := w.Wake(context.Background(), c.args); err == nil || !strings.HasPrefix(err.Error(), "refused: ") || len(*out) != 0 {
			t.Errorf("%s: %v, sent %v", what, err, *out)
		}
	}
	broken := home()
	broken.Address = "?"
	if w, out := waker(broken); w.Wake(context.Background(), wire.WakePeerArgs{MAC: asleep, Broadcast: "192.0.2.255"}) == nil || len(*out) != 0 {
		t.Error("sent from an address that can't be read")
	}
}

// The packet really goes out, to a listener on this machine's loopback: no packet leaves it.
func TestSendUDP(t *testing.T) {
	l, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	from := netip.MustParseAddrPort("127.0.0.1:0")
	want := Magic(hw(asleep))
	if err := SendUDP(context.Background(), from, l.LocalAddr().(*net.UDPAddr).AddrPort(), want); err != nil {
		t.Fatal(err)
	}
	_ = l.SetReadDeadline(time.Now().Add(5 * time.Second))
	got := make([]byte, 200)
	n, _, err := l.ReadFromUDP(got)
	if err != nil || !bytes.Equal(got[:n], want) {
		t.Fatalf("%x %v", got[:n], err)
	}
	if err := SendUDP(context.Background(), netip.MustParseAddrPort("192.0.2.1:0"), from, want); err == nil {
		t.Error("sent from an address that isn't this machine's")
	}
}
