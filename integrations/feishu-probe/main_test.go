package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	larkevent "github.com/larksuite/oapi-sdk-go/v3/event"
	"github.com/larksuite/oapi-sdk-go/v3/event/dispatcher/callback"
	larkim "github.com/larksuite/oapi-sdk-go/v3/service/im/v1"
)

func TestBridgeURL(t *testing.T) {
	for _, u := range []string{"http://127.0.0.1:9000/api/internal", "https://internal.example/api"} {
		if !validBridgeURL(u) {
			t.Fatalf("expected allowed: %s", u)
		}
	}
	for _, u := range []string{"http://internal.example/api", "https://user:password@internal.example/api", "file:///tmp/x"} {
		if validBridgeURL(u) {
			t.Fatalf("expected rejected: %s", u)
		}
	}
}

func TestForwardMessageAuthenticatesAndReportsFailure(t *testing.T) {
	status := http.StatusServiceUnavailable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/feishu/message" || r.Header.Get("Authorization") != "Bearer bridge-token" {
			t.Error("incorrect message forwarding")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	e := &larkim.P2MessageReceiveV1{EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{}}, Event: &larkim.P2MessageReceiveV1Data{}}
	if err := forwardMessage(context.Background(), srv.URL+"/internal/feishu/card-action", "bridge-token", e); err == nil {
		t.Fatal("failure must not be acknowledged")
	}
	status = http.StatusOK
	if err := forwardMessage(context.Background(), srv.URL+"/internal/feishu/card-action", "bridge-token", e); err != nil {
		t.Fatal(err)
	}
}

func TestForwardActionOnlyAcceptsSuccess(t *testing.T) {
	status := http.StatusForbidden
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bridge-token" {
			t.Error("missing bridge token")
		}
		w.WriteHeader(status)
	}))
	defer srv.Close()
	e := &callback.CardActionTriggerEvent{EventV2Base: &larkevent.EventV2Base{Header: &larkevent.EventHeader{}}, Event: &callback.CardActionTriggerRequest{}}
	if _, err := forwardAction(context.Background(), srv.URL, "bridge-token", e); err == nil {
		t.Fatal("failure must not be acknowledged")
	}
	status = http.StatusOK
	if _, err := forwardAction(context.Background(), srv.URL, "bridge-token", e); err != nil {
		t.Fatal(err)
	}
}

func TestReadBridgeApps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/internal/feishu/apps" || r.Header.Get("Authorization") != "Bearer bridge-token" {
			t.Error("incorrect apps request")
		}
		_, _ = w.Write([]byte(`{"apps":[{"app_id":"one","app_secret":"secret1","revision":1},{"app_id":"two","app_secret":"secret2","revision":3}]}`))
	}))
	defer srv.Close()
	apps, err := readBridgeApps(context.Background(), srv.URL+"/internal/feishu/card-action", "bridge-token")
	if err != nil || len(apps) != 2 || apps[1].AppID != "two" || apps[1].Revision != 3 {
		t.Fatal("failed to load multiple apps")
	}
}
