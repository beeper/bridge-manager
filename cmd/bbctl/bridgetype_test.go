package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"

	"github.com/beeper/bridge-manager/api/beeperapi"
	"github.com/beeper/bridge-manager/api/hungryapi"
)

func TestBridgeTypeAlias(t *testing.T) {
	if got := toInternalBridgeType("facebookgo"); got != "meta" {
		t.Fatalf("facebookgo mapped to %q, want meta", got)
	}
}

func TestBridgeTypeTemplates(t *testing.T) {
	for _, tc := range []struct{ stored, internal, template string }{
		{"facebookgo", "meta", "meta"}, {"slackgo", "slack", "slack"}, {"discordgo", "discord", "discord"}, {"instagramgo", "instagram", "instagram"}, {"meta", "meta", "meta"}, {"bridgev2", "bridgev2", "bridgev2"}, {"examplenet", "examplenet", "bridgev2"},
	} {
		if got := toInternalBridgeType(tc.stored); got != tc.internal {
			t.Errorf("internal %q = %q, want %q", tc.stored, got, tc.internal)
		}
		if got := storedTemplateType(tc.stored); got != tc.template {
			t.Errorf("template %q = %q, want %q", tc.stored, got, tc.template)
		}
	}
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNetworkTypeRegistration(t *testing.T) {
	cases := []struct {
		name, bridge, stored, template, override, wantTemplate, wantType, wantState string
		exists, register, get, reuse                                                bool
	}{
		{name: "new custom", bridge: "sh-example", template: "bridgev2", override: "Example.Net/v2", wantTemplate: "bridgev2", wantType: "Example.Net/v2", wantState: "STARTING"},
		{name: "known network", bridge: "sh-whatsapp-x", template: "bridgev2", override: "whatsapp", wantTemplate: "bridgev2", wantType: "whatsapp", wantState: "STARTING"},
		{name: "default", bridge: "sh-example", template: "bridgev2", wantTemplate: "bridgev2", wantType: "bridgev2", wantState: "STARTING"},
		{name: "unknown stored", bridge: "sh-example", exists: true, stored: "examplenet", override: "other", wantTemplate: "bridgev2", wantType: "examplenet", wantState: "STARTING"},
		{name: "facebook", bridge: "sh-example", exists: true, stored: "facebookgo", wantTemplate: "meta", wantType: "facebookgo", wantState: "STARTING"},
		{name: "paired generic", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", override: "slack", wantTemplate: "bridgev2", wantType: "slack", wantState: "STARTING"},
		{name: "legacy type alone", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", wantTemplate: "slack", wantType: "slack", wantState: "STARTING"},
		{name: "mismatched pair", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", override: "other", wantTemplate: "slack", wantType: "slack", wantState: "STARTING"},
		{name: "reuse pair", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", override: "slack", reuse: true, wantTemplate: "bridgev2", wantType: "slack", wantState: "STARTING"},
		{name: "reuse heisenbridge", bridge: "sh-example", exists: true, stored: "heisenbridge", reuse: true, wantTemplate: "heisenbridge", wantType: "heisenbridge", wantState: "RUNNING"},
		{name: "reuse legacy", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", reuse: true, wantTemplate: "slack", wantType: "slack", wantState: "STARTING"},
		{name: "existing register", bridge: "sh-example", exists: true, stored: "examplenet", register: true, override: "other", wantType: "examplenet", wantState: "RUNNING"},
		{name: "existing register get", bridge: "sh-example", exists: true, stored: "slack", register: true, get: true, wantType: "slack", wantState: "RUNNING"},
		{name: "register override", bridge: "sh-example", register: true, override: "examplenet", wantType: "examplenet", wantState: "RUNNING"},
		{name: "empty stored", bridge: "sh-example", exists: true, template: "bridgev2", override: "slack", wantTemplate: "bridgev2", wantType: "slack", wantState: "STARTING"},
		{name: "register default", bridge: "sh-example", register: true, wantState: "RUNNING"},
		{name: "register get", bridge: "sh-example", register: true, get: true, override: "examplenet", wantState: "RUNNING"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("BEEPER_BRIDGE_NETWORK_TYPE", "")
			oldWhoami, oldTransport := cachedWhoami, http.DefaultTransport
			t.Cleanup(func() { cachedWhoami = oldWhoami; http.DefaultTransport = oldTransport })
			cachedWhoami = &beeperapi.RespWhoami{User: beeperapi.WhoamiUser{Bridges: map[string]beeperapi.WhoamiBridge{}}}
			if tc.exists {
				cachedWhoami.User.Bridges[tc.bridge] = beeperapi.WhoamiBridge{BridgeState: beeperapi.BridgeState{IsSelfHosted: true, BridgeType: tc.stored}}
			}
			var posted map[string]any
			http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
				var body string
				switch {
				case r.URL.Host == "matrix.example.invalid" && (r.Method == "PUT" || r.Method == "GET") && strings.Contains(r.URL.Path, "/appservice/"):
					body = `{"id":"sh-example","as_token":"fake-as","hs_token":"fake-hs","sender_localpart":"bot","namespaces":{"users":[{"exclusive":true,"regex":".*"}]}}`
				case r.URL.Host == "api.example.invalid" && r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/bridge_state"):
					if err := json.NewDecoder(r.Body).Decode(&posted); err != nil {
						return nil, err
					}
					body = `{}`
				default:
					return nil, fmt.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
			})
			base := context.WithValue(context.Background(), contextKeyEnvConfig, &EnvConfig{Username: "fixture"})
			base = context.WithValue(base, contextKeyHungryClient, hungryapi.NewClient("example.invalid", "fixture", "fake-token"))
			flags := []cli.Flag{&cli.StringFlag{Name: "homeserver", Value: "example.invalid"}, &cli.StringFlag{Name: "type"}, &cli.StringFlag{Name: "network-type"}, &cli.StringSliceFlag{Name: "param"}, &cli.BoolFlag{Name: "force"}, &cli.BoolFlag{Name: "no-state"}}
			app := &cli.App{Commands: []*cli.Command{{Name: "test", Flags: flags, Action: func(ctx *cli.Context) error {
				if tc.register {
					_, err := doRegisterBridge(ctx, tc.bridge, "", tc.get)
					return err
				}
				if tc.reuse {
					selected := selectStoredTemplateType(ctx, tc.stored)
					if selected != tc.wantTemplate {
						t.Errorf("template = %q, want %q", selected, tc.wantTemplate)
					}
					_, err := doRegisterBridge(ctx, tc.bridge, selected, true)
					return err
				}
				cfg, err := doGenerateBridgeConfig(ctx, tc.bridge)
				if err == nil && cfg.BridgeType != tc.wantTemplate {
					t.Errorf("template = %q, want %q", cfg.BridgeType, tc.wantTemplate)
				}
				return err
			}}}}
			args := []string{"test-app", "test"}
			if tc.template != "" {
				args = append(args, "--type", tc.template)
			}
			if tc.override != "" {
				args = append(args, "--network-type", tc.override)
			}
			if err := app.RunContext(base, args); err != nil {
				t.Fatal(err)
			}
			if got, _ := posted["bridgeType"].(string); got != tc.wantType {
				t.Errorf("posted type = %q, want %q", got, tc.wantType)
			}
			if tc.wantType == "" {
				if _, ok := posted["bridgeType"]; ok {
					t.Error("empty bridgeType should be omitted")
				}
			}
			if got := posted["stateEvent"]; got != tc.wantState {
				t.Errorf("state = %v, want %s", got, tc.wantState)
			}
		})
	}
}

func TestNetworkTypeFlags(t *testing.T) {
	for _, command := range []*cli.Command{registerCommand, configCommand, runCommand} {
		t.Run(command.Name, func(t *testing.T) {
			t.Setenv("BEEPER_BRIDGE_NETWORK_TYPE", "From_Env")
			var got string
			app := &cli.App{Commands: []*cli.Command{{Name: command.Name, Flags: command.Flags, Action: func(ctx *cli.Context) error {
				got = ctx.String("network-type")
				return nil
			}}}}
			if err := app.Run([]string{"bbctl", command.Name}); err != nil {
				t.Fatal(err)
			}
			if got != "" {
				t.Errorf("environment set network type to %q", got)
			}
			if err := app.Run([]string{"bbctl", command.Name, "--network-type", "cli-value"}); err != nil {
				t.Fatal(err)
			}
			if got != "cli-value" {
				t.Errorf("flag set network type to %q", got)
			}
		})
	}
}
