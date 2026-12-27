// Package lan is the network this machine reaches Spanwire through (Spanwire #322, ADR 0043): what another station
// there needs to wake this machine once it is off, and sending such a wake-up packet for another one.
//
// A network that can't be read is only a missing field: nothing here delays or fails a snapshot.
package lan

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"github.com/Spanwire/station/station/internal/run"
	"github.com/Spanwire/station/station/internal/wire"
)

// MaxPrefix is the longest prefix a network may have: a /31 or /32 has no broadcast address.
const MaxPrefix = 30

// Interface is one of the machine's network interfaces, as far as waking needs it.
type Interface struct {
	Name  string
	MAC   net.HardwareAddr
	Addrs []netip.Prefix
}

// Reader reads the network of the interface that has a given address.
type Reader struct {
	OS         string                      // runtime.GOOS when empty
	Root       string                      // where /proc is; "/" when empty (tests)
	Runner     run.Runner                  // for macOS's route and arp
	Interfaces func() ([]Interface, error) // the machine's own when nil
}

// Read is the network of the interface with the address local, the station's end of its connection to Spanwire; nil
// when that interface has no MAC address (a VPN, the loopback) or no IPv4 network to broadcast in.
func (r Reader) Read(ctx context.Context, local netip.Addr) (*wire.Network, error) {
	list := r.Interfaces
	if list == nil {
		list = machine
	}
	all, err := list()
	if err != nil {
		return nil, err
	}
	i, p := holding(all, local.Unmap().WithZone(""))
	if !p.IsValid() || !wakeable(i.MAC) {
		return nil, nil
	}
	n := &wire.Network{MAC: i.MAC.String(), Address: p.String(), Broadcast: broadcast(p).String()}
	if mac := r.gateway(ctx, i.Name); wakeable(mac) {
		s := mac.String()
		n.GatewayMAC = &s
	}
	n.WakeOnLan = r.wakes(ctx, i.Name)
	return n, nil
}

// holding is the interface with the address local, and its IPv4 network: local's own, or for an IPv6 connection the
// interface's first one.
func holding(all []Interface, local netip.Addr) (Interface, netip.Prefix) {
	for _, i := range all {
		var has bool
		var own, first netip.Prefix
		for _, p := range i.Addrs {
			usable := p.Addr().Is4() && p.Bits() <= MaxPrefix && !p.Addr().IsLoopback()
			if usable && !first.IsValid() {
				first = p
			}
			if p.Addr().WithZone("") == local {
				has = true
				if usable {
					own = p
				}
			}
		}
		switch {
		case !has:
			continue
		case local.Is4():
			return i, own
		}
		return i, first
	}
	return Interface{}, netip.Prefix{}
}

// wakeable says whether mac is one network card's: 48 bits, not a group's and not zero.
func wakeable(mac net.HardwareAddr) bool {
	return len(mac) == 6 && mac[0]&1 == 0 && mac.String() != "00:00:00:00:00:00"
}

// broadcast is the last address of the IPv4 network p.
func broadcast(p netip.Prefix) netip.Addr {
	a := p.Addr().As4()
	n := binary.BigEndian.Uint32(a[:]) | uint32(1<<(32-p.Bits())-1)
	binary.BigEndian.PutUint32(a[:], n)
	return netip.AddrFrom4(a)
}

// machine lists this machine's interfaces that are up.
func machine() ([]Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	var out []Interface
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue // it went away meanwhile
		}
		x := Interface{Name: i.Name, MAC: i.HardwareAddr}
		for _, a := range addrs {
			if p, err := netip.ParsePrefix(a.String()); err == nil {
				x.Addrs = append(x.Addrs, p)
			}
		}
		out = append(out, x)
	}
	return out, nil
}

// gateway is the MAC address of the default gateway behind the interface, as the system already knows it; nil when it
// doesn't. Nothing is sent to find it out.
func (r Reader) gateway(ctx context.Context, name string) net.HardwareAddr {
	goos := r.OS
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "linux":
		return r.linuxGateway(name)
	case "darwin":
		return r.darwinGateway(ctx, name)
	}
	return nil
}

// wakes says whether the interface's card is set to react to a wake-up packet, read without root; nil where the system
// doesn't say, as in a container (ADR 0052).
func (r Reader) wakes(ctx context.Context, name string) *bool {
	goos := r.OS
	if goos == "" {
		goos = runtime.GOOS
	}
	switch goos {
	case "linux":
		return r.linuxWakes(name)
	case "darwin":
		return r.darwinWakes(ctx)
	}
	return nil
}

// linuxWakes reads the flag the card's driver keeps with its Wake-on-LAN setting: "enabled" or "disabled".
func (r Reader) linuxWakes(name string) *bool {
	root := r.Root
	if root == "" {
		root = "/"
	}
	b, err := os.ReadFile(filepath.Join(root, "sys", "class", "net", name, "device", "power", "wakeup"))
	if err != nil {
		return nil
	}
	return either(strings.TrimSpace(string(b)), "enabled", "disabled")
}

// darwinWakes asks pmset for "womp" (wake on magic packet) as it holds for the power source in use.
func (r Reader) darwinWakes(ctx context.Context) *bool {
	out, err := r.Runner.Run(ctx, run.Cmd{Name: "/usr/bin/pmset", Args: []string{"-g"}})
	if err != nil {
		return nil
	}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) >= 2 && f[0] == "womp" {
			return either(f[1], "1", "0")
		}
	}
	return nil
}

// either is true for yes, false for no, and nil for anything else.
func either(s, yes, no string) *bool {
	if s != yes && s != no {
		return nil
	}
	is := s == yes
	return &is
}

// lines are the fields of each line of a file below /proc, without its heading; none when it can't be read.
func (r Reader) lines(path string) [][]string {
	root := r.Root
	if root == "" {
		root = "/"
	}
	f, err := os.Open(filepath.Join(root, path))
	if err != nil {
		return nil
	}
	defer f.Close()
	var out [][]string
	s := bufio.NewScanner(f)
	for s.Scan() {
		out = append(out, strings.Fields(s.Text()))
	}
	if len(out) == 0 {
		return nil
	}
	return out[1:]
}

// linuxGateway reads /proc/net/route (Iface Destination Gateway Flags RefCnt Use Metric Mask …, addresses in hex, the
// machine's byte order) and /proc/net/arp (IP address, HW type, Flags, HW address, Mask, Device).
func (r Reader) linuxGateway(name string) net.HardwareAddr {
	var gateway string
	best := -1
	for _, f := range r.lines("/proc/net/route") {
		if len(f) < 8 || f[0] != name || f[1] != "00000000" || f[7] != "00000000" {
			continue
		}
		b, err := hex.DecodeString(f[2])
		metric, errMetric := strconv.Atoi(f[6])
		if err != nil || errMetric != nil || len(b) != 4 || f[2] == "00000000" || best >= 0 && metric >= best {
			continue
		}
		var a [4]byte
		binary.NativeEndian.PutUint32(a[:], binary.BigEndian.Uint32(b))
		gateway, best = netip.AddrFrom4(a).String(), metric
	}
	for _, f := range r.lines("/proc/net/arp") {
		if len(f) >= 6 && f[0] == gateway && f[5] == name {
			mac, _ := net.ParseMAC(f[3]) // zeros while it isn't known, which wakeable refuses
			return mac
		}
	}
	return nil
}

// darwinGateway asks route for the default gateway and arp for its MAC address.
func (r Reader) darwinGateway(ctx context.Context, name string) net.HardwareAddr {
	out, err := r.Runner.Run(ctx, run.Cmd{Name: "/sbin/route", Args: []string{"-n", "get", "default"}})
	if err != nil {
		return nil
	}
	said := map[string]string{}
	for _, l := range strings.Split(string(out), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok {
			said[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	gw, err := netip.ParseAddr(said["gateway"])
	if err != nil || !gw.Is4() || said["interface"] != name {
		return nil
	}
	out, err = r.Runner.Run(ctx, run.Cmd{Name: "/usr/sbin/arp", Args: []string{"-n", gw.String()}})
	if err != nil {
		return nil
	}
	// "? (192.0.2.1) at 0:0:5e:0:53:fe on en0 ifscope [ethernet]", or "at (incomplete)"
	f := strings.Fields(string(out))
	for i, w := range f {
		if w == "at" && i+1 < len(f) {
			return bsdMAC(f[i+1])
		}
	}
	return nil
}

// bsdMAC reads a MAC address as macOS's arp writes it, without leading zeros; nil when s is none.
func bsdMAC(s string) net.HardwareAddr {
	parts := strings.Split(s, ":")
	mac := make(net.HardwareAddr, len(parts))
	for i, p := range parts {
		b, err := strconv.ParseUint(p, 16, 8)
		if err != nil {
			return nil
		}
		mac[i] = byte(b)
	}
	return mac
}

// parsed is a network's own address and broadcast address, back from the wire's text.
func parsed(n *wire.Network) (own, last netip.Addr, err error) {
	p, err := netip.ParsePrefix(n.Address)
	if err != nil {
		return own, last, fmt.Errorf("this station's address: %w", err)
	}
	return p.Addr(), broadcast(p), nil
}
