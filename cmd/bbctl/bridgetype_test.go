package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/urfave/cli/v2"

	"github.com/beeper/bridge-manager/api/beeperapi"
	"github.com/beeper/bridge-manager/api/hungryapi"
)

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
		exists, register, get, reject                                               bool
	}{
		{name: "new custom", bridge: "sh-example", template: "bridgev2", override: "Example.Net/v2", wantTemplate: "bridgev2", wantType: "Example.Net/v2", wantState: "STARTING"},
		{name: "known network", bridge: "sh-whatsapp-x", template: "bridgev2", override: "whatsapp", wantTemplate: "bridgev2", wantType: "whatsapp", wantState: "STARTING"},
		{name: "default", bridge: "sh-example", template: "bridgev2", wantTemplate: "bridgev2", wantType: "bridgev2", wantState: "STARTING"},
		{name: "unknown stored", bridge: "sh-example", exists: true, stored: "examplenet", override: "other", wantTemplate: "bridgev2", wantType: "examplenet", wantState: "STARTING"},
		{name: "facebook", bridge: "sh-example", exists: true, stored: "facebookgo", wantTemplate: "meta", wantType: "facebookgo", wantState: "STARTING"},
		{name: "paired generic", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", override: "slack", wantTemplate: "bridgev2", wantType: "slack", wantState: "STARTING"},
		{name: "legacy type alone", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", wantTemplate: "slack", wantType: "slack", wantState: "STARTING"},
		{name: "mismatched pair", bridge: "sh-example", exists: true, stored: "slack", template: "bridgev2", override: "other", wantTemplate: "slack", wantType: "slack", wantState: "STARTING"},
		{name: "existing register", bridge: "sh-example", exists: true, stored: "examplenet", register: true, override: "other", wantType: "examplenet", wantState: "RUNNING"},
		{name: "existing register get", bridge: "sh-example", exists: true, stored: "slack", register: true, get: true, wantType: "slack", wantState: "RUNNING"},
		{name: "register override", bridge: "sh-example", register: true, override: "examplenet", wantType: "examplenet", wantState: "RUNNING"},
		{name: "empty stored", bridge: "sh-example", exists: true, template: "bridgev2", override: "slack", wantTemplate: "bridgev2", wantType: "slack", wantState: "STARTING"},
		{name: "register default", bridge: "sh-example", register: true, wantState: "RUNNING"},
		{name: "register get", bridge: "sh-example", register: true, get: true, override: "examplenet", wantType: "examplenet", wantState: "RUNNING"},
		{name: "stateless register get", bridge: "sh-example", exists: true, register: true, get: true, override: "examplenet", wantType: "examplenet", wantState: "RUNNING"},
		{name: "reject interactive template", bridge: "sh-example", template: "imessagego", override: "custom", reject: true},
		{name: "reject inferred template", bridge: "sh-whatsapp-x", override: "custom", reject: true},
		{name: "reject official new", bridge: "sh-example", template: "slack", override: "custom", reject: true},
		{name: "reject official stateless", bridge: "sh-example", exists: true, template: "slack", override: "custom", reject: true},
		{name: "stored official ignores override", bridge: "sh-example", exists: true, stored: "slack", override: "other", wantTemplate: "slack", wantType: "slack", wantState: "STARTING"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.reject {
				for _, name := range []string{"imessagego", "whatsapp"} {
					previous, had := askParams[name]
					askParams[name] = func(string, map[string]string) (bool, error) { return false, errors.New("unexpected parameter prompt") }
					t.Cleanup(func() {
						if had {
							askParams[name] = previous
						} else {
							delete(askParams, name)
						}
					})
				}
			}
			oldWhoami, oldTransport := cachedWhoami, http.DefaultTransport
			t.Cleanup(func() { cachedWhoami = oldWhoami; http.DefaultTransport = oldTransport })
			cachedWhoami = &beeperapi.RespWhoami{User: beeperapi.WhoamiUser{Bridges: map[string]beeperapi.WhoamiBridge{}}}
			if tc.exists {
				cachedWhoami.User.Bridges[tc.bridge] = beeperapi.WhoamiBridge{BridgeState: beeperapi.BridgeState{IsSelfHosted: true, BridgeType: tc.stored}}
			}
			var posted map[string]any
			requests := 0
			http.DefaultTransport = fakeTransport(func(r *http.Request) (*http.Response, error) {
				requests++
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
				cfg, err := doGenerateBridgeConfig(ctx, tc.bridge)
				if err == nil && !tc.reject && cfg.BridgeType != tc.wantTemplate {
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
			err := app.RunContext(base, args)
			if tc.reject {
				var userErr UserError
				if !errors.As(err, &userErr) || !strings.Contains(err.Error(), "--type bridgev2") {
					t.Errorf("expected bridgev2 UserError, got %v", err)
				}
				if requests != 0 {
					t.Errorf("rejection made %d requests", requests)
				}
				return
			}
			if err != nil {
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
			var got string
			app := &cli.App{Commands: []*cli.Command{{Name: command.Name, Flags: command.Flags, Action: func(ctx *cli.Context) error {
				got = ctx.String("network-type")
				return nil
			}}}}
			if err := app.Run([]string{"bbctl", command.Name, "--network-type", "cli-value"}); err != nil {
				t.Fatal(err)
			}
			if got != "cli-value" {
				t.Errorf("flag set network type to %q", got)
			}
		})
	}
}
