// Copyright 2026 Michael Davis
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package authentications

import (
	"context"
	"testing"
	"time"

	"github.com/Michad/tilegroxy/pkg"
	"github.com/Michad/tilegroxy/pkg/config"
	"github.com/Michad/tilegroxy/pkg/entities/authentication"
	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func hmacToken(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()

	claims["exp"] = time.Now().Add(time.Hour).Unix()
	signed, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString([]byte("hunter2"))
	require.NoError(t, err)

	return signed
}

func newScopeJWT(t *testing.T, cfg JWTConfig) *JWT {
	t.Helper()

	cfg.Algorithms = []string{"HS256"}
	cfg.Key = "hunter2"
	auth, err := JWTRegistration{}.Initialize(cfg, authentication.AuthenticationDeps{ErrorMessages: config.ErrorMessages{}})
	require.NoError(t, err)

	return auth.(*JWT)
}

type layerRestrictions struct {
	limit bool
	ids   []string
	names []string
}

func restrictionsFrom(ctx context.Context) layerRestrictions {
	limit, _ := pkg.LimitLayersFromContext(ctx)
	ids, _ := pkg.AllowedLayersFromContext(ctx)
	names, _ := pkg.AllowedLayerNamesFromContext(ctx)

	return layerRestrictions{limit: *limit, ids: *ids, names: *names}
}

func TestJwtScopePrefixes(t *testing.T) {
	const scope = "layer/a name/b layer/c other"

	tests := []struct {
		name string
		cfg  JWTConfig
		want layerRestrictions
	}{
		{"neither prefix", JWTConfig{}, layerRestrictions{ids: []string{}, names: []string{}}},
		{"ID prefix", JWTConfig{ScopeLayerIDPrefix: "layer/"}, layerRestrictions{limit: true, ids: []string{"a", "c"}, names: []string{}}},
		{"name prefix", JWTConfig{ScopeLayerNamePrefix: "name/"}, layerRestrictions{limit: true, ids: []string{}, names: []string{"b"}}},
		{"both prefixes", JWTConfig{ScopeLayerIDPrefix: "layer/", ScopeLayerNamePrefix: "name/"}, layerRestrictions{limit: true, ids: []string{"a", "c"}, names: []string{"b"}}},
		{"deprecated prefix", JWTConfig{LayerScope: true, ScopePrefix: "layer/"}, layerRestrictions{limit: true, ids: []string{"a", "c"}, names: []string{}}},
		{"deprecated empty prefix", JWTConfig{LayerScope: true}, layerRestrictions{limit: true, ids: []string{"layer/a", "name/b", "layer/c", "other"}, names: []string{}}},
		{"deprecated prefix without LayerScope", JWTConfig{ScopePrefix: "layer/"}, layerRestrictions{ids: []string{}, names: []string{}}},
		{"deprecated prefix with ID enabled", JWTConfig{ScopePrefix: "layer/", ScopeLayerIDEnabled: new(true)}, layerRestrictions{limit: true, ids: []string{"a", "c"}, names: []string{}}},
		{"deprecated LayerScope with ID prefix", JWTConfig{LayerScope: true, ScopeLayerIDPrefix: "layer/"}, layerRestrictions{limit: true, ids: []string{"a", "c"}, names: []string{}}},
		{"deprecated LayerScope with name prefix", JWTConfig{LayerScope: true, ScopePrefix: "layer/", ScopeLayerNamePrefix: "name/"}, layerRestrictions{limit: true, ids: []string{"a", "c"}, names: []string{"b"}}},
		{"ID enabled without prefix", JWTConfig{ScopeLayerIDEnabled: new(true)}, layerRestrictions{limit: true, ids: []string{"layer/a", "name/b", "layer/c", "other"}, names: []string{}}},
		{"name enabled without prefix", JWTConfig{ScopeLayerNameEnabled: new(true)}, layerRestrictions{limit: true, ids: []string{}, names: []string{"layer/a", "name/b", "layer/c", "other"}}},
		{"ID disabled despite prefix", JWTConfig{ScopeLayerIDPrefix: "layer/", ScopeLayerIDEnabled: new(false)}, layerRestrictions{ids: []string{}, names: []string{}}},
		{"name disabled despite prefix", JWTConfig{ScopeLayerIDPrefix: "layer/", ScopeLayerNamePrefix: "name/", ScopeLayerNameEnabled: new(false)}, layerRestrictions{limit: true, ids: []string{"a", "c"}, names: []string{}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.cfg.CacheSize = 10
			auth := newScopeJWT(t, tc.cfg)
			req := authRequest(t, hmacToken(t, jwt.MapClaims{"scope": scope}))

			ctx := pkg.BackgroundContext()
			require.True(t, auth.CheckAuthentication(ctx, req))
			assert.Equal(t, tc.want, restrictionsFrom(ctx))

			cachedCtx := pkg.BackgroundContext()
			require.True(t, auth.CheckAuthentication(cachedCtx, req))
			assert.Equal(t, tc.want, restrictionsFrom(cachedCtx), "cache hit must replay the same restrictions")
		})
	}
}

func TestJwtScopeLayerNamePrefix_RequiresScopeClaim(t *testing.T) {
	auth := newScopeJWT(t, JWTConfig{ScopeLayerNamePrefix: "name/"})

	assert.False(t, auth.CheckAuthentication(pkg.BackgroundContext(), authRequest(t, hmacToken(t, jwt.MapClaims{}))))
}

func TestJwtScopePrefixes_DeprecatedConflicts(t *testing.T) {
	tests := []JWTConfig{
		{ScopePrefix: "a/", ScopeLayerIDPrefix: "b/"},
		{LayerScope: true, ScopeLayerIDEnabled: new(true)},
		{LayerScope: true, ScopeLayerIDEnabled: new(false)},
	}

	for _, cfg := range tests {
		cfg.Algorithms = []string{"HS256"}
		cfg.Key = "hunter2"
		_, err := JWTRegistration{}.Initialize(cfg, authentication.AuthenticationDeps{ErrorMessages: config.ErrorMessages{ParamsMutuallyExclusive: "%v and %v"}})
		assert.Error(t, err, "%+v", cfg)
	}
}
