package self

// These tests run against a real Valkey, as tools/test-valkey.sh starts one:
//
//	DXLIB_MODULE_TEST_VALKEY=127.0.0.1:<port> DXLIB_MODULE_TEST_VALKEY_ADMIN_PASSWORD=... go test ./module/self
//
// Without the variables they are skipped.

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/donnyhardyanto/dxlib/api"
	"github.com/donnyhardyanto/dxlib/configuration"
	"github.com/donnyhardyanto/dxlib/endpoint_rate_limiter"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib/utils"
	utilsHttp "github.com/donnyhardyanto/dxlib/utils/http"
	goredis "github.com/go-redis/redis/v8"
	"github.com/google/uuid"
)

const valkeyTestRateLimitMaxAttempts = 3

// newValkeyRateLimiter points the endpoint rate limiter at a real Valkey with a key prefix of its own, allowing
// valkeyTestRateLimitMaxAttempts requests per minute in every group, and puts the previous limiter back afterwards.
func newValkeyRateLimiter(t *testing.T) {
	t.Helper()
	addr := os.Getenv("DXLIB_MODULE_TEST_VALKEY")
	if addr == "" {
		t.Skip("DXLIB_MODULE_TEST_VALKEY is not set; run tools/test-valkey.sh")
	}
	client := goredis.NewClient(&goredis.Options{Addr: addr, Password: os.Getenv("DXLIB_MODULE_TEST_VALKEY_ADMIN_PASSWORD")})
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()
	if err := client.Ping(ctx).Err(); err != nil {
		t.Fatalf("connection to Valkey at %s: %v", addr, err)
	}
	prefix := "ratelimit-test-" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	t.Cleanup(func() {
		keys, _ := client.Keys(ctx, prefix+":*").Result()
		if len(keys) > 0 {
			client.Del(ctx, keys...)
		}
	})
	previous := endpoint_rate_limiter.Manager.EndpointRateLimiter
	t.Cleanup(func() { endpoint_rate_limiter.Manager.EndpointRateLimiter = previous })
	endpoint_rate_limiter.Manager.Init(prefix, endpoint_rate_limiter.RateLimitConfig{
		MaxAttempts: valkeyTestRateLimitMaxAttempts, TimeWindow: time.Minute, BlockDuration: time.Minute,
	}, &redis.DXRedis{Connection: client, Context: ctx, Connected: true})
}

// setSystemConfiguration replaces the "system" configuration for one test.
func setSystemConfiguration(t *testing.T, data utils.JSON) {
	t.Helper()
	if configuration.Manager.Configurations == nil {
		configuration.Manager.Configurations = map[string]*configuration.DXConfiguration{}
	}
	previous, had := configuration.Manager.Configurations["system"]
	t.Cleanup(func() {
		if had {
			configuration.Manager.Configurations["system"] = previous
		} else {
			delete(configuration.Manager.Configurations, "system")
		}
	})
	configuration.Manager.Configurations["system"] = &configuration.DXConfiguration{NameId: "system", Data: &data}
}

// rateLimitedRequest builds what dxlib hands the middleware for a request from remoteAddr carrying the given
// X-Forwarded-For lines. EffectiveRequestHeader holds the transport header, as dxlib sets it for an endpoint that
// is not end-to-end encrypted.
func rateLimitedRequest(group, remoteAddr string, forwardedFor ...string) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
	req := httptest.NewRequest(http.MethodPost, "/self/login", nil)
	req.RemoteAddr = remoteAddr
	for _, v := range forwardedFor {
		req.Header.Add("X-Forwarded-For", v)
	}
	rec := httptest.NewRecorder()
	var w http.ResponseWriter = rec
	return &api.DXAPIEndPointRequest{
		Context:                req.Context(),
		EndPoint:               &api.DXAPIEndPoint{RateLimitGroupNameId: group},
		Request:                req,
		ResponseWriter:         &w,
		EffectiveRequestHeader: utilsHttp.HeaderToMapStringString(req.Header),
	}, rec
}

// sendUntilLimited runs the middleware on the requests next(1), next(2), ... and checks that the first
// valkeyTestRateLimitMaxAttempts pass and the next one is refused with 429: all of them share one bucket.
func sendUntilLimited(t *testing.T, next func(i int) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder)) {
	t.Helper()
	s := &DxmSelf{}
	for i := 1; i <= valkeyTestRateLimitMaxAttempts+1; i++ {
		aepr, rec := next(i)
		err := s.MiddlewareRequestRateLimitCheck(aepr)
		if i <= valkeyTestRateLimitMaxAttempts {
			if err != nil {
				t.Fatalf("request %d of %d refused: %v (status %d)", i, valkeyTestRateLimitMaxAttempts, err, rec.Code)
			}
			continue
		}
		if err == nil || rec.Code != http.StatusTooManyRequests {
			t.Fatalf("request %d passed the limit of %d (error %v, status %d): each request got a bucket of its own",
				i, valkeyTestRateLimitMaxAttempts, err, rec.Code)
		}
	}
}

// BUG-014: a client must not get a new rate-limit bucket by sending a new X-Forwarded-For, or by opening a new
// TCP connection (a new source port), on each request.
func TestRateLimitIgnoresForwardedForFromAnUntrustedPeer(t *testing.T) {
	newValkeyRateLimiter(t)
	setSystemConfiguration(t, utils.JSON{})

	t.Run("new X-Forwarded-For and new port on each request", func(t *testing.T) {
		group := "login-" + uuid.NewString()[:8]
		sendUntilLimited(t, func(i int) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
			return rateLimitedRequest(group, fmt.Sprintf("198.51.100.7:%d", 40000+i), fmt.Sprintf("203.0.113.%d", i))
		})
	})

	t.Run("new port on each request, no header", func(t *testing.T) {
		group := "login-" + uuid.NewString()[:8]
		sendUntilLimited(t, func(i int) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
			return rateLimitedRequest(group, fmt.Sprintf("[2001:db8::7]:%d", 40000+i))
		})
	})

	t.Run("new X-Forwarded-For in the end-to-end encrypted payload's header", func(t *testing.T) {
		group := "login-" + uuid.NewString()[:8]
		sendUntilLimited(t, func(i int) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
			aepr, rec := rateLimitedRequest(group, "198.51.100.8:40000")
			aepr.EffectiveRequestHeader = map[string]string{"X-Forwarded-For": fmt.Sprintf("203.0.113.%d", i)}
			return aepr, rec
		})
	})
}

// BUG-014: behind a trusted proxy that appends the client's address, a client that forges the first entry of
// X-Forwarded-For on each request still shares one bucket, keyed on the address the proxy appended.
func TestRateLimitBehindATrustedProxyIgnoresAForgedFirstEntry(t *testing.T) {
	newValkeyRateLimiter(t)
	setSystemConfiguration(t, utils.JSON{"rate_limit": utils.JSON{"trusted_proxies": []any{"10.0.0.0/8"}}})

	group := "login-" + uuid.NewString()[:8]
	sendUntilLimited(t, func(i int) (*api.DXAPIEndPointRequest, *httptest.ResponseRecorder) {
		return rateLimitedRequest(group, fmt.Sprintf("10.0.0.2:%d", 40000+i), fmt.Sprintf("192.0.2.%d, 198.51.100.9", i))
	})

	// Another client behind the same proxy has a bucket of its own.
	aepr, rec := rateLimitedRequest(group, "10.0.0.2:41000", "198.51.100.10")
	if err := (&DxmSelf{}).MiddlewareRequestRateLimitCheck(aepr); err != nil {
		t.Fatalf("another client behind the proxy was refused: %v (status %d)", err, rec.Code)
	}
}
