package idempotency

import (
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"

	"github.com/redis/go-redis/v9"
)

// FailureClass names why Redis did not do its work, without the text of the
// error, which can name the user, a key or the address.
func FailureClass(err error) string {
	var refusal redis.Error
	if !errors.As(err, &refusal) {
		return ConnectionClass(err)
	}
	switch text := refusal.Error(); {
	// A script reports a command that the user may not run with a text of its own.
	case redis.IsPermissionError(err), strings.Contains(text, "ACL failure in script"):
		return "permission"
	case redis.IsAuthError(err), strings.HasPrefix(text, "ERR AUTH "),
		text == "ERR Client sent AUTH, but no password is set", text == "ERR invalid password":
		// The last three are the texts of servers before version 6.
		return "auth"
	case redis.IsOOMError(err):
		return "memory"
	case redis.IsReadOnlyError(err):
		return "read_only"
	}
	return "refused"
}

// ConnectionClass names what went wrong with a connection to Redis.
func ConnectionClass(err error) string {
	var (
		timeout     net.Error
		certificate *tls.CertificateVerificationError
		network     *net.OpError
	)
	switch {
	case errors.As(err, &timeout) && timeout.Timeout(), errors.Is(err, redis.ErrPoolTimeout):
		return "timeout"
	case errors.As(err, &certificate), errors.As(err, &network) && network.Op == "remote error":
		// A TLS alert of the server comes as a remote error.
		return "tls"
	case errors.As(err, &network), errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		// Redis, or a proxy in front of it, can also close an open connection.
		return "connection"
	}
	return "other"
}
