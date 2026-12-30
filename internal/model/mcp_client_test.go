package model

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/mcpjungle/mcpjungle/pkg/types"
	"gorm.io/datatypes"
)

func TestMcpClient_CheckHasServerAccess(t *testing.T) {
	cases := []struct {
		name      string
		allow     datatypes.JSON
		effective []string
		server    string
		want      bool
	}{
		{
			name:   "nil allow list",
			allow:  datatypes.JSON(nil),
			server: "server-1",
			want:   false,
		},
		{
			name:   "empty array",
			allow:  datatypes.JSON("[]"),
			server: "server-1",
			want:   false,
		},
		{
			name:   "global wildcard grants access",
			allow:  datatypes.JSON(fmt.Sprintf(`["%s"]`, types.AllowAllMcpServers)),
			server: "any-server",
			want:   true,
		},
		{
			name:   "global wildcard mixed with other names",
			allow:  datatypes.JSON(fmt.Sprintf(`["%s","server-a","server-b"]`, types.AllowAllMcpServers)),
			server: "any-server",
			want:   true,
		},
		{
			name:   "exact match allowed",
			allow:  datatypes.JSON(`["server-a","server-b"]`),
			server: "server-b",
			want:   true,
		},
		{
			name:   "exact match not present",
			allow:  datatypes.JSON(`["server-a","server-b"]`),
			server: "server-c",
			want:   false,
		},
		{
			name:   "malformed json returns false",
			allow:  datatypes.JSON("not-json"),
			server: "server-a",
			want:   false,
		},
		{
			name:      "server resolved from a tool group binding is allowed",
			allow:     datatypes.JSON("[]"),
			effective: []string{"group-server"},
			server:    "group-server",
			want:      true,
		},
		{
			name:      "server outside the resolved tool groups is denied",
			allow:     datatypes.JSON("[]"),
			effective: []string{"group-server"},
			server:    "some-other-server",
			want:      false,
		},
		{
			name:      "static allow list still applies next to resolved groups",
			allow:     datatypes.JSON(`["static-server"]`),
			effective: []string{"group-server"},
			server:    "static-server",
			want:      true,
		},
		{
			name:      "wildcard in resolved servers grants access",
			allow:     datatypes.JSON("[]"),
			effective: []string{types.AllowAllMcpServers},
			server:    "any-server",
			want:      true,
		},
	}

	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &McpClient{AllowList: tc.allow, EffectiveAllowedServers: tc.effective}
			got := client.CheckHasServerAccess(tc.server)
			if got != tc.want {
				t.Fatalf("case %q: CheckHasServerAccess(%q) = %v, want %v", tc.name, tc.server, got, tc.want)
			}
		})
	}
}

func TestMcpClient_GetAllowedToolGroups(t *testing.T) {
	tests := []struct {
		name    string
		raw     datatypes.JSON
		want    []string
		wantErr bool
	}{
		{name: "nil groups", raw: nil, want: []string{}},
		{name: "empty array", raw: datatypes.JSON("[]"), want: []string{}},
		{name: "populated", raw: datatypes.JSON(`["development","support"]`), want: []string{"development", "support"}},
		{name: "malformed", raw: datatypes.JSON("not-json"), wantErr: true},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &McpClient{AllowedToolGroups: tc.raw}
			got, err := client.GetAllowedToolGroups()
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got groups %v", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}
