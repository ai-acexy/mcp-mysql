package route

import (
	"context"
	"errors"
	"net"
)

// Failure 保留失败的实际阶段。底层错误只用于本地分类，不能直接发给客户端。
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

// 上游代理先失败时，外层 SSH 不得覆盖原有分类。
func classifyDial(d Dial, layer string) Dial {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := d(ctx, network, address)
		if err == nil {
			return conn, nil
		}
		var timeout net.Error
		code := layer + "_CONNECTION_FAILED"
		if layer == "PROXY" {
			// x/net 的 SOCKS5 认证错误没有导出的类型，仅识别依赖中固定的错误文本。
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
