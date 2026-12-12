// Loopback-only HTTPS fixture for browser tests. No router data or OS accounts.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http/httptest"
	"os"

	"github.com/mihakralj/vyview/internal/auth"
	"github.com/mihakralj/vyview/internal/demo"
)

func main() {
	user, password := os.Getenv("TEST_OPERATOR"), os.Getenv("TEST_PASSWORD")
	if user == "" || password == "" {
		log.Fatal("test credentials required")
	}
	ui, err := demo.Handler()
	if err != nil {
		log.Fatal(err)
	}
	manager := auth.NewManager(auth.Config{
		Mode: "vyos", Hostname: "fixture-router",
		Verify: func(_ context.Context, u, p string) error {
			if u != user || p != password {
				return errors.New("invalid test credentials")
			}
			return nil
		},
	})
	server := httptest.NewTLSServer(manager.Wrap(ui))
	defer server.Close()
	fmt.Println(server.URL)
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		log.Fatal(err)
	}
}
