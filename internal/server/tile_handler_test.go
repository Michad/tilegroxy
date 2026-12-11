// Copyright 2024 Michael Davis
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

package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Michad/tilegroxy/internal/authentications"
	"github.com/Michad/tilegroxy/internal/caches"
	"github.com/Michad/tilegroxy/internal/configload"
	"github.com/Michad/tilegroxy/internal/images"
	"github.com/Michad/tilegroxy/internal/layers"
	"github.com/Michad/tilegroxy/pkg"
	"github.com/Michad/tilegroxy/pkg/config"
	"github.com/Michad/tilegroxy/pkg/entities/authentication"
	"github.com/Michad/tilegroxy/pkg/entities/cache"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func configToEntities(cfg config.Config) (*layers.LayerGroup, authentication.Authentication, error) {
	caches, err1 := caches.ConstructCacheRegistry(context.Background(), cfg.Cache, cfg.DefaultCache, nil, cache.CacheDeps{ErrorMessages: cfg.Error.Messages})
	auth, err2 := authentications.ConstructAuth(cfg.Authentication, authentication.AuthenticationDeps{ErrorMessages: cfg.Error.Messages})
	layerGroup, err3 := layers.ConstructLayerGroup(context.Background(), cfg, caches, nil, nil, nil)

	return layerGroup, auth, errors.Join(err1, err2, err3)
}

func Test_TileHandler_AllowedArea(t *testing.T) {
	cfg := config.DefaultConfig()
	mainProvider := make(map[string]interface{})
	mainProvider["name"] = "static"
	mainProvider["color"] = "FFF"
	cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "main", Provider: mainProvider})
	var auth authentication.Authentication
	var tileCache cache.Cache
	auth = authentications.Noop{}
	tileCache = caches.Noop{}
	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(tileCache), nil, nil, nil)
	require.NoError(t, err)

	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	ctx := pkg.BackgroundContext()
	b, _ := pkg.TileRequest{LayerName: "l", Z: 10, X: 12, Y: 12}.GetBounds()

	ctxAllowedArea, _ := pkg.AllowedAreaFromContext(ctx)
	*ctxAllowedArea = *b

	req1 := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main/10/10/10", nil).WithContext(ctx)
	req1.SetPathValue("layer", "main")
	req1.SetPathValue("z", "10")
	req1.SetPathValue("x", "10")
	req1.SetPathValue("y", "10")

	w1 := httptest.NewRecorder()

	handler.ServeHTTP(w1, req1)

	r1 := w1.Result()
	defer func() { require.NoError(t, r1.Body.Close()) }()
	assert.Equal(t, 401, r1.StatusCode)

	req2 := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main/10/12/12", nil).WithContext(ctx)
	req2.SetPathValue("layer", "main")
	req2.SetPathValue("z", "10")
	req2.SetPathValue("x", "12")
	req2.SetPathValue("y", "12")

	w2 := httptest.NewRecorder()

	handler.ServeHTTP(w2, req2)
	r2 := w2.Result()
	defer func() { require.NoError(t, r2.Body.Close()) }()
	assert.Equal(t, http.StatusOK, r2.StatusCode)
}

func Test_TileHandler_Proxy(t *testing.T) {
	var query string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query = r.URL.RawQuery
		w.WriteHeader(http.StatusOK)
		b, _ := images.GetStaticImage("color:FFF")
		_, err := w.Write(*b)
		assert.NoError(t, err)
	}))
	defer ts.Close()

	cfg := config.DefaultConfig()
	cfg.Client.ContentTypes = append(cfg.Client.ContentTypes, "text/html; charset=UTF-8")
	cfg.Client.UnknownLength = new(true)
	mainProvider := make(map[string]interface{})
	mainProvider["name"] = "proxy"
	t.Setenv("TEST", "t")
	mainProvider["url"] = ts.URL + "?a={layer.a}&b={ctx.user}&t={env.TEST}&z={z}&y={y}&x={x}"
	cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "main", Pattern: "main_{a}", Provider: mainProvider, Client: &cfg.Client})
	var auth authentication.Authentication
	var tileCache cache.Cache
	auth = authentications.Noop{}
	tileCache = caches.Noop{}
	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(tileCache), nil, nil, nil)
	require.NoError(t, err)

	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	ctx := pkg.BackgroundContext()

	ctxUserID, _ := pkg.UserIDFromContext(ctx)
	*ctxUserID = "hi"

	req1 := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main/10/10/10", nil).WithContext(ctx)
	req1.SetPathValue("layer", "main_test")
	req1.SetPathValue("z", "10")
	req1.SetPathValue("x", "10")
	req1.SetPathValue("y", "10")

	w1 := httptest.NewRecorder()

	handler.ServeHTTP(w1, req1)

	r1 := w1.Result()
	defer func() { require.NoError(t, r1.Body.Close()) }()
	assert.Equal(t, http.StatusOK, r1.StatusCode)
	assert.Equal(t, "a=test&b=hi&t=t&z=10&y=10&x=10", query)
}

func Test_TileHandler_RefToStatic(t *testing.T) {
	cfg := config.DefaultConfig()
	mainProvider := make(map[string]interface{})
	mainProvider["name"] = "static"
	mainProvider["color"] = "FFF"
	refProvider := make(map[string]interface{})
	refProvider["name"] = "ref"
	refProvider["layer"] = "main_white"
	cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "main", Pattern: "main_{something}", Provider: mainProvider})
	cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "ref", Pattern: "test", Provider: refProvider})
	var auth authentication.Authentication
	var tileCache cache.Cache
	auth = authentications.Noop{}
	tileCache = caches.Noop{}
	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(tileCache), nil, nil, nil)
	require.NoError(t, err)

	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/test/10/10/10", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "test")
	req1.SetPathValue("z", "10")
	req1.SetPathValue("x", "10")
	req1.SetPathValue("y", "10")

	w1 := httptest.NewRecorder()

	handler.ServeHTTP(w1, req1)
	res1 := w1.Result()
	defer func() { require.NoError(t, res1.Body.Close()) }()

	assert.Equal(t, http.StatusOK, res1.StatusCode)
	b1, err := io.ReadAll(res1.Body)
	require.NoError(t, err)

	req2 := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main_a/10/10/10", nil).WithContext(pkg.BackgroundContext())
	req2.SetPathValue("layer", "main_a")
	req2.SetPathValue("z", "10")
	req2.SetPathValue("x", "10")
	req2.SetPathValue("y", "10")

	w2 := httptest.NewRecorder()

	handler.ServeHTTP(w2, req2)

	res2 := w2.Result()
	defer func() { require.NoError(t, res2.Body.Close()) }()

	assert.Equal(t, http.StatusOK, res2.StatusCode)
	b2, err := io.ReadAll(res2.Body)
	require.NoError(t, err)

	assert.Equal(t, b2, b1)

	img, _ := images.GetStaticImage("color:FFF")
	assert.Equal(t, *img, b1)
}

func Test_TileHandler_ExecuteCustom(t *testing.T) {
	cfg := config.DefaultConfig()
	mainProvider := make(map[string]interface{})
	mainProvider["name"] = "static"
	mainProvider["color"] = "FFF"
	cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "color2", SkipCache: true, Provider: mainProvider})
	cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "color", SkipCache: true, Provider: mainProvider})
	auth := make(map[string]interface{})
	auth["name"] = "custom"
	authToken := make(map[string]interface{})
	auth["token"] = authToken
	authToken["header"] = "X-Token"
	auth["script"] = `
    package custom
    import (
    	"os"
    	"time"

    	"tilegroxy/tilegroxy"
    )
    func validate(token string) tilegroxy.ValidationResult {
    	if string(token) == "hunter2" {
    		return tilegroxy.ValidationResult{Pass: true, Expiration: time.Now().Add(1 * time.Hour), UserID: "user", AllowedLayers: []string{"color"}}
    	}
    	return tilegroxy.ValidationResult{Pass: false, Expiration: time.Now().Add(1000 * time.Hour)}
    }`

	tileCache := caches.Noop{}
	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(tileCache), nil, nil, nil)
	require.NoError(t, err)

	authO, err := authentications.ConstructAuth(auth, authentication.AuthenticationDeps{ErrorMessages: cfg.Error.Messages})
	require.NoError(t, err)

	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, authO, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12341/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	res1 := w1.Result()
	defer func() { require.NoError(t, res1.Body.Close()) }()
	assert.Equal(t, 401, res1.StatusCode)

	req2 := httptest.NewRequest(http.MethodGet, "http://localhost:12341/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req2.Header.Add("X-Token", "hunter2")
	req2.SetPathValue("layer", "color")
	req2.SetPathValue("z", "8")
	req2.SetPathValue("x", "12")
	req2.SetPathValue("y", "32")

	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)
	res2 := w2.Result()
	defer func() { require.NoError(t, res2.Body.Close()) }()
	assert.Equal(t, http.StatusOK, res2.StatusCode)

	req3 := httptest.NewRequest(http.MethodGet, "http://localhost:12341/tiles/color2/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req3.Header.Add("X-Token", "hunter2")
	req3.SetPathValue("layer", "color2")
	req3.SetPathValue("z", "8")
	req3.SetPathValue("x", "12")
	req3.SetPathValue("y", "32")

	w3 := httptest.NewRecorder()
	handler.ServeHTTP(w3, req3)
	res3 := w3.Result()
	defer func() { require.NoError(t, res3.Body.Close()) }()
	assert.Equal(t, 401, res3.StatusCode)
}

func Test_TileHandler_ExecuteJWT(t *testing.T) {
	configRaw := `server:
  port: 12349
Authentication:
  name: jwt
  Algorithm: HS256
  Key: hunter2
  MaxExpiration: 4294967295
  ExpectedAudience: audience
  ExpectedSubject: subject
  ExpectedIssuer: issuer
  ExpectedScope: tile
layers:
  - id: color
    provider:
      name: static
      color: "FFFFFF"
`
	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req1)
	resp1 := w.Result()
	defer func() { require.NoError(t, resp1.Body.Close()) }()

	assert.Equal(t, 401, resp1.StatusCode)

	req2 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req2.SetPathValue("layer", "color")
	req2.SetPathValue("z", "8")
	req2.SetPathValue("x", "12")
	req2.SetPathValue("y", "32")
	req2.Header.Add("Authorization", "Bearer eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJzdWJqZWN0IiwiYXVkIjoiYXVkaWVuY2UiLCJpc3MiOiJpc3N1ZXIiLCJzY29wZSI6InNvbWV0aGluZyB0aWxlIG90aGVyIiwibmFtZSI6IkpvaG4gRG9lIiwiaWF0IjoxNTE2MjM5MDIyLCJleHAiOjQyOTQ5NjcyOTV9.6jOBwjsvFcJXGkaleXB-75F6J3CjaQYuRELJPfvOfQE")

	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)
	resp2 := w2.Result()
	defer func() { require.NoError(t, resp2.Body.Close()) }()

	assert.Equal(t, http.StatusOK, resp2.StatusCode)
}

// A custom auth that scopes the caller to a concrete name produced by a pattern layer must let
// that exact sublayer through while still denying its siblings. The gate matches the pattern
// layer's ID ("main"), not the requested concrete name, so this exercises the concrete-name path.
func Test_TileHandler_ExecuteCustom_LayerScope_PatternSublayer(t *testing.T) {
	cfg := config.DefaultConfig()
	mainProvider := map[string]interface{}{"name": "static", "color": "FFF"}
	cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "main", Pattern: "main_{a}", SkipCache: true, Provider: mainProvider})

	auth := map[string]interface{}{"name": "custom"}
	auth["token"] = map[string]interface{}{"header": "X-Token"}
	auth["script"] = `
    package custom
    import (
    	"time"

    	"tilegroxy/tilegroxy"
    )
    func validate(token string) tilegroxy.ValidationResult {
    	if string(token) == "hunter2" {
    		return tilegroxy.ValidationResult{Pass: true, Expiration: time.Now().Add(1 * time.Hour), UserID: "user", AllowedLayers: []string{"main_test"}}
    	}
    	return tilegroxy.ValidationResult{Pass: false, Expiration: time.Now().Add(1000 * time.Hour)}
    }`

	lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(caches.Noop{}), nil, nil, nil)
	require.NoError(t, err)
	authO, err := authentications.ConstructAuth(auth, authentication.AuthenticationDeps{ErrorMessages: cfg.Error.Messages})
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, authO, lg)))
	require.NoError(t, err)

	serve := func(layer, token string) int {
		req := httptest.NewRequest(http.MethodGet, "http://localhost:12351/tiles/"+layer+"/8/12/32", nil).WithContext(pkg.BackgroundContext())
		if token != "" {
			req.Header.Add("X-Token", token)
		}
		req.SetPathValue("layer", layer)
		req.SetPathValue("z", "8")
		req.SetPathValue("x", "12")
		req.SetPathValue("y", "32")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		res := w.Result()
		require.NoError(t, res.Body.Close())
		return res.StatusCode
	}

	// No token -> unauthenticated
	assert.Equal(t, 401, serve("main_test", ""))
	// Scoped to the exact concrete sublayer -> allowed
	assert.Equal(t, http.StatusOK, serve("main_test", "hunter2"))
	// A sibling sublayer of the same pattern the caller wasn't scoped to -> denied
	assert.Equal(t, 401, serve("main_other", "hunter2"))
}

// The built-in jwt layerScope path maps a "tile/<name>" scope to a concrete name. When that name is
// produced by a pattern layer the caller must still reach it, and only it.
func Test_TileHandler_ExecuteJWT_LayerScope_PatternSublayer(t *testing.T) {
	configRaw := `server:
  port: 12350
Authentication:
  name: jwt
  Algorithm: HS256
  Key: hunter2
  MaxExpiration: 4294967295
  LayerScope: true
  ScopePrefix: "tile/"
layers:
  - id: scoped
    pattern: "te{x}t"
    provider:
      name: static
      color: "FFFFFF"
`
	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	// Valid JWT with scope=tile/test -> AllowedLayers=["test"]
	const scopeTestToken = "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiJzdWJqZWN0IiwiYXVkIjoiYXVkaWVuY2UiLCJpc3MiOiJpc3N1ZXIiLCJzY29wZSI6InRpbGUvdGVzdCIsIm5hbWUiOiJKb2huIERvZSIsImlhdCI6MTUxNjIzOTAyMiwiZXhwIjo0Mjk0OTY3Mjk1fQ.j_-4ERnaVdkscbfjMKavieAtVH7GhZIBr5kwnKNHEAI"

	serve := func(layer, bearer string) int {
		req := httptest.NewRequest(http.MethodGet, "http://localhost:12350/tiles/"+layer+"/8/12/32", nil).WithContext(pkg.BackgroundContext())
		if bearer != "" {
			req.Header.Add("Authorization", "Bearer "+bearer)
		}
		req.SetPathValue("layer", layer)
		req.SetPathValue("z", "8")
		req.SetPathValue("x", "12")
		req.SetPathValue("y", "32")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		res := w.Result()
		require.NoError(t, res.Body.Close())
		return res.StatusCode
	}

	// No token -> unauthenticated
	assert.Equal(t, 401, serve("test", ""))
	// Scope names the concrete sublayer "test" (matched by pattern te{x}t) -> allowed
	assert.Equal(t, http.StatusOK, serve("test", scopeTestToken))
	// "text" matches the same pattern layer but isn't in scope -> denied
	assert.Equal(t, 401, serve("text", scopeTestToken))
}

// Only checks it starts up and rejects unauthenticated requests for now
func Test_TileHandler_ExecuteStaticRandomKey(t *testing.T) {

	configRaw := `server:
  port: 12348
Authentication:
  name: static key
layers:
  - id: color
    provider:
      name: static
      color: "FFFFFF"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req1)
	resp := w.Result()
	defer func() { require.NoError(t, resp.Body.Close()) }()

	assert.Equal(t, 401, resp.StatusCode)
}

func Test_TileHandler_ExecuteStatic(t *testing.T) {

	configRaw := `server:
  port: 12347
Authentication:
  name: static key
  key: hunter2
layers:
  - id: color
    provider:
      name: static
      color: "FFFFFF"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	resp1 := w1.Result()
	defer func() { require.NoError(t, resp1.Body.Close()) }()

	assert.Equal(t, 401, resp1.StatusCode)

	req2 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req2.Header.Add("Authorization", "Bearer hunter2")
	req2.SetPathValue("layer", "color")
	req2.SetPathValue("z", "8")
	req2.SetPathValue("x", "12")
	req2.SetPathValue("y", "32")

	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)
	resp2 := w2.Result()
	defer func() { require.NoError(t, resp2.Body.Close()) }()

	assert.Equal(t, http.StatusOK, resp2.StatusCode)
}

// Without conditional requests browsers re-fetch every tile on every pan and zoom
func Test_TileHandler_ETagAndConditionalRequest(t *testing.T) {
	configRaw := `server:
  port: 12348
layers:
  - id: color
    provider:
      name: static
      color: "FFFFFF"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12348/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	resp1 := w1.Result()
	defer func() { require.NoError(t, resp1.Body.Close()) }()

	require.Equal(t, http.StatusOK, resp1.StatusCode)
	etag := resp1.Header.Get("ETag")
	require.NotEmpty(t, etag, "expected an ETag header on a successful tile response")

	req2 := httptest.NewRequest(http.MethodGet, "http://localhost:12348/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req2.Header.Set("If-None-Match", etag)
	req2.SetPathValue("layer", "color")
	req2.SetPathValue("z", "8")
	req2.SetPathValue("x", "12")
	req2.SetPathValue("y", "32")

	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)
	resp2 := w2.Result()
	defer func() { require.NoError(t, resp2.Body.Close()) }()

	assert.Equal(t, http.StatusNotModified, resp2.StatusCode)
	body2, err := io.ReadAll(resp2.Body)
	require.NoError(t, err)
	assert.Empty(t, body2, "304 response must not include a body")
}

func Test_TileHandler_ExecuteErrorText(t *testing.T) {
	configRaw := `server:
  port: 12346
Error:
  mode: "text"
authentication:
  name: static key
layers:
  - id: color
    provider:
      name: static
      color: "FFFFFF"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	resp := w1.Result()
	defer func() { require.NoError(t, resp.Body.Close()) }()
	fmt.Printf("Header %v\n", resp.Header)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, 401, resp.StatusCode)
	assert.Equal(t, "Not authorized", string(body))
	assert.Nil(t, resp.Header["X-Error-Message"])
	assert.Equal(t, "text/plain; charset=utf-8", resp.Header.Get("Content-Type"), "error responses must carry a Content-Type")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"), "error responses must never be cached, especially with AlwaysOK where the status alone can't signal failure to a CDN")
}

func Test_TileHandler_ExecuteErrorImage(t *testing.T) {
	configRaw := `server:
  port: 12345
Error:
  mode: "image"
authentication:
  name: static key
layers:
  - id: color
    provider:
      name: static
      color: "FFFFFF"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	resp := w1.Result()
	defer func() { require.NoError(t, resp.Body.Close()) }()
	fmt.Printf("Header %v\n", resp.Header)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	img, _ := images.GetStaticImage(images.KeyImageUnauthorized)

	assert.Equal(t, 401, resp.StatusCode)
	assert.Equal(t, *img, body)
	assert.Nil(t, resp.Header["X-Error-Message"])
	assert.Equal(t, "image/png", resp.Header.Get("Content-Type"), "error responses must carry a Content-Type")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"), "error responses must never be cached, especially with AlwaysOK where the status alone can't signal failure to a CDN")
}

// Regression test for #768: an mvt layer's errors must use the vector error image and Content-Type, not PNG
func Test_TileHandler_ExecuteErrorImage_Mvt(t *testing.T) {
	configRaw := `server:
  port: 12345
Error:
  mode: "image"
authentication:
  name: none
layers:
  - id: vector
    maxzoom: 5
    provider:
      name: compositemvt
      providers:
        - name: static
          image: "embedded:box.mvt"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	// z8 exceeds the layer's maxzoom of 5, so this hits the bounds error path rather than auth
	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/vector/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "vector")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	resp := w1.Result()
	defer func() { require.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	img, _ := images.GetStaticImage(images.KeyMvtEmpty)

	assert.Equal(t, 400, resp.StatusCode)
	assert.Equal(t, *img, body)
	assert.Equal(t, "application/vnd.mapbox-vector-tile", resp.Header.Get("Content-Type"), "error responses for vector-tile layers must not be PNG")
	assert.Equal(t, "no-store", resp.Header.Get("Cache-Control"))
}

// A client expecting MLT can't decode an MVT error tile
func Test_TileHandler_Mlt(t *testing.T) {
	configRaw := `server:
  port: 12345
Error:
  mode: "image"
authentication:
  name: none
layers:
  - id: vector
    maxzoom: 5
    provider:
      name: static
      image: "embedded:box.mlt"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	request := func(z string) *http.Response {
		req := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/vector/"+z+"/0/0", nil).WithContext(pkg.BackgroundContext())
		req.SetPathValue("layer", "vector")
		req.SetPathValue("z", z)
		req.SetPathValue("x", "0")
		req.SetPathValue("y", "0")

		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)

		return w.Result()
	}

	resp := request("2")
	defer func() { require.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	box, _ := images.GetStaticImage(images.KeyMltBox)

	assert.Equal(t, 200, resp.StatusCode)
	assert.Equal(t, *box, body)
	assert.Equal(t, "application/vnd.maplibre-tile", resp.Header.Get("Content-Type"))

	resp = request("8")
	defer func() { require.NoError(t, resp.Body.Close()) }()
	body, err = io.ReadAll(resp.Body)
	require.NoError(t, err)

	assert.Equal(t, 400, resp.StatusCode)
	assert.Empty(t, body)
	assert.Equal(t, "application/vnd.maplibre-tile", resp.Header.Get("Content-Type"))
}

// The choice of image would leak the layer's data type to an unauthenticated caller, so auth failures are always PNG
func Test_TileHandler_ExecuteErrorImage_Mvt_AuthAlwaysPng(t *testing.T) {
	configRaw := `server:
  port: 12345
Error:
  mode: "image"
authentication:
  name: static key
layers:
  - id: vector
    provider:
      name: compositemvt
      providers:
        - name: static
          image: "embedded:box.mvt"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/vector/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "vector")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	resp := w1.Result()
	defer func() { require.NoError(t, resp.Body.Close()) }()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	img, _ := images.GetStaticImage(images.KeyImageUnauthorized)

	assert.Equal(t, 401, resp.StatusCode)
	assert.Equal(t, *img, body)
	assert.Equal(t, "image/png", resp.Header.Get("Content-Type"))
}

func Test_TileHandler_ExecuteErrorImageHeader(t *testing.T) {
	configRaw := `server:
  port: 12345
Error:
  mode: "image+header"
authentication:
  name: static key
layers:
  - id: color
    provider:
      name: static
      color: "FFFFFF"
`

	cfg, err := configload.LoadConfig(configRaw)
	require.NoError(t, err)
	lg, auth, err := configToEntities(cfg)
	require.NoError(t, err)
	handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, auth, lg)))
	require.NoError(t, err)

	req1 := httptest.NewRequest(http.MethodGet, "http://localhost:12349/tiles/color/8/12/32", nil).WithContext(pkg.BackgroundContext())
	req1.SetPathValue("layer", "color")
	req1.SetPathValue("z", "8")
	req1.SetPathValue("x", "12")
	req1.SetPathValue("y", "32")

	w1 := httptest.NewRecorder()
	handler.ServeHTTP(w1, req1)
	resp := w1.Result()
	defer func() { require.NoError(t, resp.Body.Close()) }()
	fmt.Printf("Header %v\n", resp.Header)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	img, _ := images.GetStaticImage(images.KeyImageUnauthorized)

	assert.Equal(t, 401, resp.StatusCode)
	assert.Equal(t, *img, body)
	assert.NotNil(t, resp.Header["X-Error-Message"])
}

// The *url.Error from an unreachable upstream used to reach the response with the API key in it.
func Test_TileHandler_UnreachableUpstreamOmitsURL(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := listener.Addr().String()
	require.NoError(t, listener.Close())

	for _, mode := range []string{config.ModeErrorPlainText, config.ModeErrorImageHeader} {
		t.Run(mode, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.Error.Mode = mode
			cfg.Layers = append(cfg.Layers, config.LayerConfig{ID: "main", Provider: map[string]interface{}{
				"name": "proxy",
				"url":  "http://" + addr + "/{z}/{x}/{y}.png?key=SECRETKEY",
			}})
			lg, err := layers.ConstructLayerGroup(context.Background(), cfg, caches.NewSingleCacheRegistry(caches.Noop{}), nil, nil, nil)
			require.NoError(t, err)
			handler, err := newTileHandler(newGenerationHolder(testServing(&cfg, authentications.Noop{}, lg)))
			require.NoError(t, err)

			req := httptest.NewRequest(http.MethodGet, "http://example.com/tiles/main/1/1/1", nil).WithContext(pkg.BackgroundContext())
			req.SetPathValue("layer", "main")
			req.SetPathValue("z", "1")
			req.SetPathValue("x", "1")
			req.SetPathValue("y", "1")

			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			resp := w.Result()
			defer func() { require.NoError(t, resp.Body.Close()) }()
			body, err := io.ReadAll(resp.Body)
			require.NoError(t, err)

			assert.Equal(t, http.StatusInternalServerError, resp.StatusCode)
			assert.NotContains(t, string(body), "SECRETKEY")
			assert.NotContains(t, resp.Header.Get("X-Error-Message"), "SECRETKEY")
			if mode == config.ModeErrorPlainText {
				assert.Equal(t, cfg.Error.Messages.ProviderError, string(body))
			} else {
				assert.Equal(t, cfg.Error.Messages.ProviderError, resp.Header.Get("X-Error-Message"))
			}
		})
	}
}

func Test_EtagFor_Deterministic(t *testing.T) {
	a := etagFor([]byte("hello"))
	b := etagFor([]byte("hello"))
	c := etagFor([]byte("world"))

	assert.Equal(t, a, b)
	assert.NotEqual(t, a, c)
	assert.True(t, strings.HasPrefix(a, `"`) && strings.HasSuffix(a, `"`), "ETag should be a quoted string per RFC 9110")
}

func Test_RequestETagMatches(t *testing.T) {
	etag := etagFor([]byte("hello"))

	assert.False(t, requestETagMatches("", etag))
	assert.True(t, requestETagMatches("*", etag))
	assert.True(t, requestETagMatches(etag, etag))
	assert.True(t, requestETagMatches("W/"+etag, etag), "weak validators should still match per If-None-Match semantics")
	assert.True(t, requestETagMatches(`"something-else", `+etag, etag), "should match anywhere in a comma-separated list")
	assert.False(t, requestETagMatches(`"something-else"`, etag))
}
