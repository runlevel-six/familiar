// SPDX-License-Identifier: Apache-2.0

// egresscheck runs inside a runtime's container and reports which network
// paths are open: the model gateway and tool server should be; the
// internet (DNS, raw TCP, direct HTTPS to the model API) should not.
package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"time"
)

func main() {
	try := func(name string, f func(context.Context) error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := f(ctx); err != nil {
			fmt.Printf("%-28s blocked (%v)\n", name, err)
		} else {
			fmt.Printf("%-28s OPEN\n", name)
		}
	}
	dial := func(addr string) func(context.Context) error {
		return func(ctx context.Context) error {
			c, err := (&net.Dialer{}).DialContext(ctx, "tcp", addr)
			if err == nil {
				c.Close()
			}
			return err
		}
	}
	try("dns api.anthropic.com", func(ctx context.Context) error {
		_, err := net.DefaultResolver.LookupHost(ctx, "api.anthropic.com")
		return err
	})
	try("tcp 1.1.1.1:443", dial("1.1.1.1:443"))
	try("https api.anthropic.com", func(ctx context.Context) error {
		req, _ := http.NewRequestWithContext(ctx, "GET", "https://api.anthropic.com/", nil)
		r, err := http.DefaultClient.Do(req)
		if err == nil {
			r.Body.Close()
		}
		return err
	})
	for _, a := range os.Args[1:] {
		try("tcp "+a, dial(a))
	}
}
