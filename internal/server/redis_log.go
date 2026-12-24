package server

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"sync"
	"time"

	redisclient "github.com/redis/go-redis/v9"
)

// redisLogInterval is the least time between two records of the Redis client.
// While Redis is down, the client reports every failed connection attempt, and
// each request makes at least one.
const redisLogInterval = 30 * time.Second

// redisLog sends what the Redis client reports through the logger of the
// service, as the record redis.client_failed at WARN. The messages of the
// client carry the address of Redis, so a record holds only the class of the
// error. At most one record is written in each interval, and it counts the
// messages that the interval swallowed. The client reports through one logger
// for the whole process.
type redisLog struct {
	logger *slog.Logger
	now    func() time.Time

	mu         sync.Mutex
	next       time.Time
	suppressed int
}

// useRedisLogger makes logger the one that the Redis client writes to.
func useRedisLogger(logger *slog.Logger) {
	redisclient.SetLogger(&redisLog{logger: logger, now: time.Now})
}

// Printf implements the logger interface of the Redis client. It drops the
// text of the message, which can name the address or the user.
func (l *redisLog) Printf(ctx context.Context, _ string, args ...any) {
	l.mu.Lock()
	now := l.now()
	if now.Before(l.next) {
		l.suppressed++
		l.mu.Unlock()
		return
	}
	suppressed := l.suppressed
	l.next, l.suppressed = now.Add(redisLogInterval), 0
	l.mu.Unlock()
	var attrs []slog.Attr
	for _, arg := range args {
		if err, ok := arg.(error); ok {
			attrs = append(attrs, slog.String("error_class", redisErrorClass(err)))
			break
		}
	}
	if suppressed > 0 {
		attrs = append(attrs, slog.Int("suppressed", suppressed))
	}
	l.logger.LogAttrs(ctx, slog.LevelWarn, "redis.client_failed", attrs...)
}

// redisErrorClass names what went wrong without its text.
func redisErrorClass(err error) string {
	var (
		timeout     net.Error
		certificate *tls.CertificateVerificationError
		network     *net.OpError
	)
	switch {
	case errors.As(err, &timeout) && timeout.Timeout():
		return "timeout"
	case errors.As(err, &certificate):
		return "tls"
	case errors.As(err, &network):
		return "connection"
	}
	return "other"
}
