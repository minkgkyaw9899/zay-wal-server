// Package valkey opens the official valkey-go client.
package valkey

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"os"
	"time"

	vk "github.com/valkey-io/valkey-go"
)

type Options struct {
	Addr, Username, Password, CAFile string
	TLS                              bool
}

// Open connects. TLS verification is always on, with an optional private CA file.
func Open(ctx context.Context, o Options) (vk.Client, error) {
	opt := vk.ClientOption{
		InitAddress: []string{o.Addr}, Username: o.Username, Password: o.Password,
		DisableCache: true, ForceSingleClient: true,
	}
	if o.TLS {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if o.CAFile != "" {
			pem, err := os.ReadFile(o.CAFile)
			if err != nil {
				return nil, errors.New("valkey: cannot read CA file")
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("valkey: CA file has no certificates")
			}
			cfg.RootCAs = pool
		}
		opt.TLSConfig = cfg
	}
	c, err := vk.NewClient(opt)
	if err != nil {
		return nil, errors.New("valkey: cannot connect")
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := c.Do(pctx, c.B().Ping().Build()).Error(); err != nil {
		c.Close()
		return nil, errors.New("valkey: ping failed")
	}
	return c, nil
}
