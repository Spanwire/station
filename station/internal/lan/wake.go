package lan

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/Spanwire/station/station/internal/wire"
)

// Port is where a wake-up packet goes: discard. The network card reads the packet; no program does.
const Port = 9

// ErrOff refuses to wake a machine where this one's owner turned waking off, or its boundary keeps it out.
var ErrOff = errors.New("refused: waking machines is off on this station (wakeOnLan in its configuration)")

// Waker sends wake-up packets for other machines in this machine's own network, and nowhere else.
type Waker struct {
	// Network reads the network this machine is in now.
	Network func(ctx context.Context) *wire.Network
	// Send sends one packet; SendUDP when nil (tests never send one).
	Send func(ctx context.Context, from, to netip.AddrPort, packet []byte) error
}

// Wake sends the magic packet for a's MAC address to this machine's own broadcast address. It refuses any other
// address, so that no command can make a station send something elsewhere.
func (w Waker) Wake(ctx context.Context, a wire.WakePeerArgs) error {
	mac, err := net.ParseMAC(a.MAC)
	if err != nil || !wakeable(mac) {
		return fmt.Errorf("refused: %q is not the address of one network card", a.MAC)
	}
	n := w.Network(ctx)
	if n == nil {
		return errors.New("refused: this station knows no network of its own to wake a machine in")
	}
	own, last, err := parsed(n)
	if err != nil {
		return err
	}
	if to, err := netip.ParseAddr(a.Broadcast); err != nil || to != last {
		return fmt.Errorf("refused: %s is not the broadcast address of this station's network", a.Broadcast)
	}
	send := w.Send
	if send == nil {
		send = SendUDP
	}
	return send(ctx, netip.AddrPortFrom(own, 0), netip.AddrPortFrom(last, Port), Magic(mac))
}

// Magic is the packet that wakes the network card mac: six bytes ff, then the address sixteen times.
func Magic(mac net.HardwareAddr) []byte {
	return append(bytes.Repeat([]byte{0xff}, 6), bytes.Repeat(mac, 16)...)
}

// SendUDP sends one UDP packet. Go allows broadcasting on every UDP socket it opens.
func SendUDP(ctx context.Context, from, to netip.AddrPort, packet []byte) error {
	d := net.Dialer{LocalAddr: net.UDPAddrFromAddrPort(from)}
	c, err := d.DialContext(ctx, "udp4", to.String())
	if err != nil {
		return err
	}
	defer c.Close()
	_, err = c.Write(packet)
	return err
}
