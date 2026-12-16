package route

import (
	"context"
	"errors"
	"net"
)

// Failure records the actual stage. Underlying errors are for local classification only.
type Failure struct {
	Code string
	Err  error
}

func (f *Failure) Error() string { return f.Err.Error() }
func (f *Failure) Unwrap() error { return f.Err }

func failed(code string, err error) error {
	var inner *Failure
	if errors.As(err, &inner) {
		return err
	}
	return &Failure{Code: code, Err: err}
}

// Preserve the upstream proxy failure when SSH reports a secondary error.
func classifyDial(d Dial, layer string) Dial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := d(ctx, network, address)
		if err == nil {
			return conn, nil
		}
		var timeout net.Error
		code := layer + "_CONNECTION_FAILED"
		if layer == "PROXY" {
			// The x/net SOCKS5 authentication error has no exported type. Match only its known text.
			cause := err
			for errors.Unwrap(cause) != nil {
				cause = errors.Unwrap(cause)
			}
			switch {
			case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.As(err, &timeout) && timeout.Timeout():
				code = "PROXY_TIMEOUT"
			case cause.Error() == "username/password authentication failed" || cause.Error() == "no acceptable authentication methods":
				code = "PROXY_AUTH_FAILED"
			}
		}
		return nil, failed(code, err)
	}
}
