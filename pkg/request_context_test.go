// Copyright 2026 Michael Davis
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package pkg_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/Michad/tilegroxy/pkg"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func Test_CopyAuthRestrictions(t *testing.T) {
	from := pkg.BackgroundContext()
	to := pkg.BackgroundContext()

	limitLayers, ok := pkg.LimitLayersFromContext(from)
	require.True(t, ok)
	*limitLayers = true
	allowedLayers, ok := pkg.AllowedLayersFromContext(from)
	require.True(t, ok)
	*allowedLayers = []string{"a", "b"}
	allowedNames, ok := pkg.AllowedLayerNamesFromContext(from)
	require.True(t, ok)
	*allowedNames = []string{"c_1"}
	partial, ok := pkg.LimitAreaPartialFromContext(from)
	require.True(t, ok)
	*partial = true
	area, ok := pkg.AllowedAreaFromContext(from)
	require.True(t, ok)
	*area = pkg.Bounds{South: 1, North: 2, West: 3, East: 4}
	user, ok := pkg.UserIDFromContext(from)
	require.True(t, ok)
	*user = "someone"
	tenant, ok := pkg.TenantIDFromContext(from)
	require.True(t, ok)
	*tenant = "acme-corp"

	pkg.CopyAuthRestrictions(from, to)

	newLimitLayers, _ := pkg.LimitLayersFromContext(to)
	assert.True(t, *newLimitLayers)
	newAllowedLayers, _ := pkg.AllowedLayersFromContext(to)
	assert.Equal(t, []string{"a", "b"}, *newAllowedLayers)
	newAllowedNames, _ := pkg.AllowedLayerNamesFromContext(to)
	assert.Equal(t, []string{"c_1"}, *newAllowedNames)
	newPartial, _ := pkg.LimitAreaPartialFromContext(to)
	assert.True(t, *newPartial)
	newArea, _ := pkg.AllowedAreaFromContext(to)
	assert.Equal(t, pkg.Bounds{South: 1, North: 2, West: 3, East: 4}, *newArea)
	newUser, _ := pkg.UserIDFromContext(to)
	assert.Equal(t, "someone", *newUser)
	newTenant, _ := pkg.TenantIDFromContext(to)
	assert.Equal(t, "acme-corp", *newTenant)
}

// A later change to one context must not reach the other
func Test_CopyAuthRestrictions_DoesNotAlias(t *testing.T) {
	from := pkg.BackgroundContext()
	to := pkg.BackgroundContext()

	pkg.CopyAuthRestrictions(from, to)

	area, _ := pkg.AllowedAreaFromContext(to)
	*area = pkg.Bounds{South: 5, North: 6, West: 7, East: 8}

	fromArea, _ := pkg.AllowedAreaFromContext(from)
	assert.Equal(t, pkg.Bounds{}, *fromArea)
}

// Contexts not built by NewRequestContext lack the auth values, and must be a no-op rather than panic
func Test_CopyAuthRestrictions_MissingValues(t *testing.T) {
	to := pkg.BackgroundContext()

	assert.NotPanics(t, func() { pkg.CopyAuthRestrictions(t.Context(), to) })
	assert.NotPanics(t, func() { pkg.CopyAuthRestrictions(to, t.Context()) })
}

// Mirrors UserIDFromContext's default so field resolvers treat unset and empty the same
func Test_TenantIDFromContext_DefaultsToEmptyString(t *testing.T) {
	ctx := pkg.BackgroundContext()

	tenant, ok := pkg.TenantIDFromContext(ctx)
	require.True(t, ok)
	assert.Empty(t, *tenant)
}

func Test_SetIdentity(t *testing.T) {
	ctx := pkg.BackgroundContext()

	pkg.SetIdentity(ctx, "someone", "acme-corp")

	user, ok := pkg.UserIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "someone", *user)

	tenant, ok := pkg.TenantIDFromContext(ctx)
	require.True(t, ok)
	require.Equal(t, "acme-corp", *tenant)
}

// A plain stdlib context carries none of the identity pointers
func Test_SetIdentity_PlainContext(t *testing.T) {
	require.NotPanics(t, func() {
		pkg.SetIdentity(context.Background(), "someone", "acme-corp")
	})
}

func Test_NewRequestContext_IP(t *testing.T) {
	tests := []struct {
		remoteAddr string
		expected   string
	}{
		{"192.0.2.10:54321", "192.0.2.10"},
		{"[2001:db8::1]:54321", "2001:db8::1"},
		{"[::1]:1234", "::1"},
		{"/run/tilegroxy.sock", "/run/tilegroxy.sock"},
		{"", ""},
	}

	for _, test := range tests {
		t.Run(test.remoteAddr, func(t *testing.T) {
			req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://example.com/tiles/1/2/3", nil)
			require.NoError(t, err)
			req.RemoteAddr = test.remoteAddr

			ctx := pkg.NewRequestContext(req)
			assert.Equal(t, test.expected, ctx.Value("ip"))
		})
	}
}
