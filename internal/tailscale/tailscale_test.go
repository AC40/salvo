package tailscale

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func server(t *testing.T) (*Client, *[]string) {
	t.Helper()
	var calls []string
	devices := []Device{
		{ID: "100", Hostname: "ci", Name: "ci.tail1.ts.net"},
		{ID: "200", Hostname: "ci", Name: "ci-1.tail1.ts.net"},
		{ID: "300", Hostname: "laptop", Name: "laptop.tail1.ts.net", KeyExpiryDisable: true},
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("Authorization") != "Bearer tskey-api-good" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /tailnet/-/devices":
			_ = json.NewEncoder(w).Encode(map[string]any{"devices": devices})
		case "POST /tailnet/-/keys":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			create := body["capabilities"].(map[string]any)["devices"].(map[string]any)["create"].(map[string]any)
			if create["reusable"] != false || create["preauthorized"] != true || create["ephemeral"] != false {
				t.Errorf("auth key capabilities: %v", create)
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"key": "tskey-auth-once"})
		case "POST /device/200/key", "DELETE /device/200":
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such thing"}`))
		}
	}))
	t.Cleanup(srv.Close)
	c := New(" tskey-api-good\n")
	c.Base = srv.URL
	return c, &calls
}

func TestAuthKeyAndExpiry(t *testing.T) {
	c, calls := server(t)
	ctx := context.Background()
	key, err := c.AuthKey(ctx, "salvo ci")
	if err != nil || key != "tskey-auth-once" {
		t.Fatalf("AuthKey: %q %v", key, err)
	}
	// Two devices are named ci. The newer one is the machine that just joined.
	if err := c.DisableKeyExpiry(ctx, "ci"); err != nil {
		t.Fatal(err)
	}
	if last := (*calls)[len(*calls)-1]; last != "POST /device/200/key" {
		t.Errorf("expiry was set on %q", last)
	}
	// Nothing to do for a device that has it already.
	n := len(*calls)
	if err := c.DisableKeyExpiry(ctx, "laptop"); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != n+1 {
		t.Errorf("a device with expiry off got another call: %v", (*calls)[n:])
	}
	if err := c.DisableKeyExpiry(ctx, "ghost"); err == nil {
		t.Error("no error for a device that is not in the tailnet")
	}
	if err := c.Remove(ctx, "ci"); err != nil {
		t.Fatal(err)
	}
	if err := c.Remove(ctx, "ghost"); err != nil {
		t.Errorf("removing a missing device: %v", err)
	}
}

func TestBadKey(t *testing.T) {
	c, _ := server(t)
	c.Key = "tskey-api-old"
	if _, err := c.Devices(context.Background()); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("want ErrUnauthorized, got %v", err)
	}
}
