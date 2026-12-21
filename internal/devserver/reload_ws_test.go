package devserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestReloadWebSocket(t *testing.T) {
	for _, tc := range []struct {
		name     string
		tunneled bool
		command  string
	}{
		{name: "local", command: "templ generate"},
		{name: "tunnel", tunneled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rules := []WatchRule{{Name: "templ", Cmd: "templ generate"}}
			broker := NewSSEBroker(rules, nil, nil, false, false, false, true, true)
			mux := http.NewServeMux()
			mux.Handle("/__hamr/reload", broker.Handler())
			var handler http.Handler = mux
			if tc.tunneled {
				handler = blockDevCommands(handler)
			}
			server, ln, err := ListenAndServeProxy("127.0.0.1:0", handler)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = server.Close() })

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			conn, _, err := websocket.Dial(ctx, "ws://"+ln.Addr().String()+"/__hamr/reload", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.CloseNow() }()

			read := func() SSEEvent {
				t.Helper()
				var event SSEEvent
				if err := wsjson.Read(ctx, conn, &event); err != nil {
					t.Fatal(err)
				}
				return event
			}
			check := func(want SSEEvent) {
				t.Helper()
				if got := read(); got != want {
					t.Fatalf("received %+v, want %+v", got, want)
				}
			}

			check(SSEEvent{Type: "connected", Data: "ok"})
			event := read()
			var config sseConfig
			if event.Type != "config" {
				t.Fatalf("received %+v, want config", event)
			}
			if err := json.Unmarshal([]byte(event.Data), &config); err != nil {
				t.Fatal(err)
			}
			if len(config.Rules) != 1 || config.Rules[0].Name != "templ" ||
				config.Rules[0].Cmd != tc.command || config.ConsoleCapture != !tc.tunneled {
				t.Fatalf("unexpected config: %s", event.Data)
			}
			check(SSEEvent{Type: EvDarkFilter, Data: "on"})

			output := outputEvent("templ", "private output", "")
			buildError := buildErrorEvent("templ", "private build error")
			broker.Broadcast(output)
			broker.Broadcast(buildError)
			if tc.tunneled {
				check(buildErrorEvent("templ", tunnelHiddenOutput))
			} else {
				check(output)
				check(buildError)
			}

			reload := SSEEvent{Type: EvReload, Data: "full"}
			broker.Broadcast(reload)
			check(reload)

			// A config restart closes the proxy without a shutdown event.
			// The browser relies on the socket closing to reconnect.
			if err := server.Close(); err != nil {
				t.Fatal(err)
			}
			if _, _, err := conn.Read(ctx); err == nil || ctx.Err() != nil {
				t.Fatalf("expected a disconnect before timeout, read error %v, context error %v", err, ctx.Err())
			}
		})
	}
}
