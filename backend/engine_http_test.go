package backend

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// An endpoint that takes the connection and never answers is given up.
func TestHTTPSilence(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	b, err := engineHTTP().New(Conn{Options: map[string]string{"url": "http://" + l.Addr().String() + "/v1", "login": "none", "silence": "0.3"}})
	if err != nil {
		t.Fatal(err)
	}
	began := time.Now()
	_, err = b.Chat(context.Background(), Request{Messages: []Message{{"user", "hi"}}}, func(string) {})
	if err == nil || !strings.Contains(err.Error(), "nothing arrived from the endpoint for 300ms") {
		t.Errorf("error: %v", err)
	}
	if d := time.Since(began); d > 2*time.Second {
		t.Errorf("took %v", d)
	}
	if _, err := engineHTTP().New(Conn{Options: map[string]string{"url": "http://x/v1", "silence": "-1"}}); err == nil {
		t.Error("a negative silence was taken")
	}
}
