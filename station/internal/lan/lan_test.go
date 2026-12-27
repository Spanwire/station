package lan

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

const gatewayMAC = "00:00:5e:00:53:fe"

func hw(s string) net.HardwareAddr {
	m, _ := net.ParseMAC(s)
	return m
}

// interfaces are a loopback, two cards and a VPN without a MAC address.
func interfaces() ([]Interface, error) {
	p := netip.MustParsePrefix
	return []Interface{
		{Name: "lo", Addrs: []netip.Prefix{p("127.0.0.1/8"), p("::1/128")}},
		{Name: "en0", MAC: hw("00:00:5e:00:53:01"), Addrs: []netip.Prefix{p("2001:db8::1/64"), p("192.0.2.10/24"), p("192.0.2.200/32")}},
		{Name: "en1", MAC: hw("00:00:5e:00:53:02"), Addrs: []netip.Prefix{p("198.51.100.130/25")}},
		{Name: "vpn0", Addrs: []netip.Prefix{p("203.0.113.5/24")}},
	}, nil
}

// linux is a reader of a machine whose /proc holds the routes and the neighbours given.
func linux(t *testing.T, route, arp string) Reader {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "proc", "net"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{"route": route, "arp": arp} {
		if err := os.WriteFile(filepath.Join(root, "proc", "net", name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return Reader{OS: "linux", Root: root, Interfaces: interfaces}
}

const (
	routeHead = "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	arpHead   = "IP address       HW type     Flags       HW address            Mask     Device\n"
	// 192.0.2.1 and 192.0.2.2 as a little-endian machine writes them, the second with a worse metric
	routes = routeHead +
		"en1\t00000000\t016433C6\t0003\t0\t0\t10\t00000000\t0\t0\t0\n" +
		"en0\t00000000\t020200C0\t0003\t0\t0\t200\t00000000\t0\t0\t0\n" +
		"en0\t00000000\t010200C0\t0003\t0\t0\t100\t00000000\t0\t0\t0\n" +
		"en0\t000200C0\t00000000\t0001\t0\t0\t100\t00FFFFFF\t0\t0\t0\n"
	neighbours = arpHead +
		"192.0.2.2        0x1         0x2         00:00:5e:00:53:fd     *        en0\n" +
		"192.0.2.1        0x1         0x2         00:00:5e:00:53:fe     *        en0\n"
)

func read(t *testing.T, r Reader, local string) *wire.Network {
	t.Helper()
	n, err := r.Read(context.Background(), netip.MustParseAddr(local))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestReadTheInterfaceOfTheConnection(t *testing.T) {
	r := linux(t, routes, neighbours)
	for _, local := range []string{"192.0.2.10", "::ffff:192.0.2.10", "2001:db8::1"} {
		n := read(t, r, local)
		if n == nil || n.MAC != "00:00:5e:00:53:01" || n.Address != "192.0.2.10/24" || n.Broadcast != "192.0.2.255" || n.GatewayMAC == nil || *n.GatewayMAC != gatewayMAC {
			t.Errorf("%s: %+v", local, n)
		}
	}
	// a gateway the system doesn't know the MAC address of
	if n := read(t, r, "198.51.100.130"); n == nil || n.Broadcast != "198.51.100.255" || n.GatewayMAC != nil {
		t.Errorf("%+v", n)
	}
}

func TestReadNothingToWakeBy(t *testing.T) {
	r := linux(t, routes, neighbours)
	for what, local := range map[string]string{"loopback": "127.0.0.1", "VPN": "203.0.113.5", "gone": "192.0.2.77", "no broadcast": "192.0.2.200"} {
		if n := read(t, r, local); n != nil {
			t.Errorf("%s: %+v", what, n)
		}
	}
	r.Interfaces = func() ([]Interface, error) { return nil, errors.New("no interfaces") }
	if _, err := r.Read(context.Background(), netip.MustParseAddr("192.0.2.10")); err == nil {
		t.Error("the error is lost")
	}
}

func TestLinuxGatewayNotKnown(t *testing.T) {
	for what, r := range map[string]Reader{
		"incomplete": linux(t, routes, arpHead+"192.0.2.1        0x1         0x0         00:00:00:00:00:00     *        en0\n"),
		"no route":   linux(t, routeHead, neighbours),
		"garbage":    linux(t, routeHead+"en0\t00000000\tx\t0003\t0\t0\t0\t00000000\n\n", neighbours),
		"empty":      linux(t, "", ""),
		"no /proc":   {OS: "linux", Root: t.TempDir(), Interfaces: interfaces},
		"other OS":   {OS: "plan9", Interfaces: interfaces},
	} {
		if n := read(t, r, "192.0.2.10"); n == nil || n.GatewayMAC != nil {
			t.Errorf("%s: %+v", what, n)
		}
	}
}

// says answers macOS's route and arp.
type says map[string]string

func (s says) Run(_ context.Context, c run.Cmd) ([]byte, error) {
	out, ok := s[c.String()]
	if !ok {
		return nil, errors.New("exit status 1")
	}
	return []byte(out), nil
}

func TestDarwinGateway(t *testing.T) {
	const route, arp = "/sbin/route -n get default", "/usr/sbin/arp -n 192.0.2.1"
	const to = "   route to: default\ndestination: default\n    gateway: 192.0.2.1\n  interface: en0\n"
	for what, c := range map[string]struct {
		runner says
		want   string
	}{
		"known":              {says{route: to, arp: "? (192.0.2.1) at 0:0:5e:0:53:fe on en0 ifscope [ethernet]\n"}, gatewayMAC},
		"incomplete":         {says{route: to, arp: "? (192.0.2.1) at (incomplete) on en0 ifscope [ethernet]\n"}, ""},
		"arp knows none":     {says{route: to, arp: "192.0.2.1 (192.0.2.1) -- no entry\n"}, ""},
		"arp fails":          {says{route: to}, ""},
		"no default route":   {says{}, ""},
		"another interface":  {says{route: strings.Replace(to, "en0", "en1", 1), arp: "? (192.0.2.1) at 0:0:5e:0:53:fe on en1\n"}, ""},
		"no gateway address": {says{route: strings.Replace(to, "192.0.2.1", "link#5", 1)}, ""},
	} {
		n := read(t, Reader{OS: "darwin", Runner: c.runner, Interfaces: interfaces}, "192.0.2.10")
		got := ""
		if n.GatewayMAC != nil {
			got = *n.GatewayMAC
		}
		if got != c.want {
			t.Errorf("%s: %q", what, got)
		}
	}
}

// The machine's own interfaces can be read; which there are depends on the machine.
func TestMachine(t *testing.T) {
	all, err := machine()
	if err != nil {
		t.Fatal(err)
	}
	if n, err := (Reader{}).Read(context.Background(), netip.MustParseAddr("127.0.0.1")); err != nil || n != nil {
		t.Fatalf("%+v %v, interfaces %+v", n, err, all)
	}
}

func TestLinuxWakes(t *testing.T) {
	yes, no := true, false
	for said, want := range map[string]*bool{"enabled\n": &yes, "disabled\n": &no, "\n": nil} {
		r := linux(t, routes, neighbours)
		dir := filepath.Join(r.Root, "sys", "class", "net", "en0", "device", "power")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "wakeup"), []byte(said), 0o600); err != nil {
			t.Fatal(err)
		}
		if n := read(t, r, "192.0.2.10"); n == nil || !reflect.DeepEqual(n.WakeOnLan, want) {
			t.Errorf("%q: %+v", said, n)
		}
	}
	// a container has no such file
	if n := read(t, linux(t, routes, neighbours), "192.0.2.10"); n == nil || n.WakeOnLan != nil {
		t.Errorf("%+v", n)
	}
}

func TestDarwinWakes(t *testing.T) {
	yes, no := true, false
	for said, want := range map[string]*bool{
		"Currently in use:\n standby              1\n womp                 1\n": &yes,
		"Currently in use:\n womp                 0\n":                          &no,
		"Currently in use:\n standby              1\n":                          nil,
	} {
		r := Reader{OS: "darwin", Interfaces: interfaces, Runner: says{"/usr/bin/pmset -g": said}}
		if n := read(t, r, "192.0.2.10"); n == nil || !reflect.DeepEqual(n.WakeOnLan, want) {
			t.Errorf("%q: %+v", said, n)
		}
	}
	r := Reader{OS: "darwin", Interfaces: interfaces, Runner: says{}}
	if n := read(t, r, "192.0.2.10"); n == nil || n.WakeOnLan != nil {
		t.Errorf("%+v", n)
	}
}
