package config

import (
	"errors"
	"net"
	"net/netip"
)

// parseHTTPBindAddr reads HTTP_BIND_ADDR: one IP address without a port, zone
// or brackets. Unlike MCP_BIND_ADDR it allows the wildcard addresses, and it
// refuses multicast addresses the same way. An IPv4-mapped IPv6 address
// becomes its IPv4 form, which opens the same socket.
func parseHTTPBindAddr(value string) (netip.Addr, error) {
	address, err := netip.ParseAddr(value)
	if err != nil || address.Zone() != "" || isMulticast(address) {
		return netip.Addr{}, errors.New("HTTP_BIND_ADDR must be one IPv4 or IPv6 address such as 127.0.0.1, ::1, 10.0.0.5, 0.0.0.0 or ::, with no port, name, zone, brackets, white space or multicast address; leave it empty for every address")
	}
	return address.Unmap(), nil
}

// ListenAddress is the address the HTTP API listens on, as host:port.
func (c Config) ListenAddress() string {
	if !c.BindAddr.IsValid() {
		return net.JoinHostPort("", c.Port)
	}
	return net.JoinHostPort(c.BindAddr.String(), c.Port)
}

// HealthcheckAddress is the address the healthcheck command asks. It is the
// listening address, except that no address or a wildcard address is asked at
// the loopback address of IPv4.
func (c Config) HealthcheckAddress() string {
	if !c.BindAddr.IsValid() || c.BindAddr.IsUnspecified() {
		return net.JoinHostPort("127.0.0.1", c.Port)
	}
	return net.JoinHostPort(c.BindAddr.String(), c.Port)
}
