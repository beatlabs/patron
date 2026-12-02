// Package cache provides a cache control and implementation components for http routes.
package cache

import (
	"context"
	"fmt"
	"hash/crc32"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/beatlabs/patron/cache"
	"github.com/beatlabs/patron/observability/log"
)

type validationContext int

const (
	// validation due to normal expiry in terms of ttl setting.
	ttlValidation validationContext = iota + 1
	// maxAgeValidation represents a validation , happening due to max-age  Header requirements.
	maxAgeValidation
	// minFreshValidation represents a validation , happening due to min-fresh  Header requirements.
	minFreshValidation

	// HeaderCacheControl is the Header key for cache related values.
	// note : it is case-sensitive.
	HeaderCacheControl = "Cache-Control"
	// HeaderETagHeader is the constant representing the Etag http header.
	HeaderETagHeader = "Etag"

	controlMinFresh     = "min-fresh"
	controlNoCache      = "no-cache"
	controlNoStore      = "no-store"
	controlOnlyIfCached = "only-if-cached"
	controlEmpty        = ""

	headerCacheMaxAge    = "max-age"
	headerMustRevalidate = "must-revalidate"
	headerWarning        = "Warning"
)

// NowSeconds returns the current unix timestamp in seconds.
var NowSeconds = func() int64 {
	return time.Now().Unix()
}

// validator is a conditional function on an objects age and the configured ttl.
type validator func(age, ttl int64) (bool, validationContext)

// expiryCheck is the main validator that checks that the entry has not expired e.g. is stale.
var expiryCheck validator = func(age, ttl int64) (bool, validationContext) {
	return age <= ttl, ttlValidation
}

// control is the model of the request parameters regarding the cache control.
type control struct {
	noCache         bool
	forceCache      bool
	warning         string
	validators      []validator
	expiryValidator validator
}

// executor is the function returning a cache Response object from the underlying implementation.
type executor func(now int64, key string) *response

// handler wraps an execution logic with a cache layer
// exec is the processor func that the cache will wrap
// rc is the route cache implementation to be used.
func handler(exec executor, rc *RouteCache) func(request *handlerRequest) (response *handlerResponse, e error) {
	return func(request *handlerRequest) (*handlerResponse, error) {
		now := NowSeconds()

		key := request.getKey()

		var rsp *response

		if hasNoAgeConfig(rc.age.min, rc.age.max) {
			rsp = exec(now, key)
			return &rsp.Response, rsp.Err
		}

		cfg := extractRequestHeaders(request.header, rc.age.min, rc.age.max-rc.age.min)
		if cfg.expiryValidator == nil {
			cfg.expiryValidator = expiryCheck
		}

		rsp = getResponse(request.ctx, cfg, request.route, key, now, rc, exec)
		if rsp.Err != nil {
			return nil, rsp.Err
		}

		if isCacheableStatusCode(rsp.Response.StatusCode) {
			addResponseHeaders(now, rsp.Response.Header, rsp, rc.age.max)
			if !rsp.FromCache && !cfg.noCache {
				save(request.ctx, request.route, key, rsp, rc.cache, time.Duration(rc.age.max)*time.Second)
			}
		}

		return &rsp.Response, nil
	}
}

// getResponse will get the appropriate Response either using the cache or the executor.
func getResponse(ctx context.Context, cfg *control, path, key string, now int64, rc *RouteCache, exec executor) *response {
	if cfg.noCache {
		return exec(now, key)
	}

	rsp := get(ctx, key, rc)
	if rsp == nil {
		observeCacheMiss(ctx, path)
		response := exec(now, key)
		return response
	}
	if rsp.Err != nil {
		slog.Error("failure during cache interaction", log.ErrorAttr(rsp.Err))
		observeCacheErr(ctx, path)
		return exec(now, key)
	}
	// if the object has expired
	if isValid, cx := isValid(now-rsp.LastValid, rc.age.max, append(cfg.validators, cfg.expiryValidator)...); !isValid {
		tmpRsp := exec(now, key)
		// if we could not retrieve a fresh Response,
		// serve the last cached value, with a Warning Header
		if cfg.forceCache || tmpRsp.Err != nil {
			rsp.Warning = "last-valid"
			observeCacheHit(ctx, path)
		} else {
			oldAge := now - rsp.LastValid
			rsp = tmpRsp
			observeCacheEvict(ctx, path, cx, oldAge)
		}
	} else {
		// add any Warning generated while parsing the headers
		rsp.Warning = cfg.warning
		observeCacheHit(ctx, path)
	}

	return rsp
}

func isValid(age, maxAge int64, validators ...validator) (bool, validationContext) {
	if len(validators) == 0 {
		return false, 0
	}
	for _, validator := range validators {
		if isValid, cx := validator(age, maxAge); !isValid {
			return false, cx
		}
	}
	return true, 0
}

// get is the implementation that will provide a response instance from the cache,
// if it exists.
func get(ctx context.Context, key string, rc *RouteCache) *response {
	resp, ok, err := rc.cache.Get(ctx, key)
	if err != nil {
		return &response{Err: fmt.Errorf("could not read cache value for [ key = %v , Err = %w ]", key, err)}
	}
	if !ok {
		return nil
	}
	if b, ok := resp.([]byte); ok {
		r := &response{}
		err := r.decode(b)
		if err != nil {
			return &response{Err: fmt.Errorf("could not decode cached bytes as response for key %s: %w", key, err)}
		}
		r.FromCache = true
		return r
	}
	// NOTE : we need to do this hack to bypass the redis go client implementation of returning result as string instead of bytes
	if b, ok := resp.(string); ok {
		r := &response{}
		err := r.decode([]byte(b))
		if err != nil {
			return &response{Err: fmt.Errorf("could not decode cached string as response for key %s: %w", key, err)}
		}
		r.FromCache = true
		return r
	}

	return &response{Err: fmt.Errorf("could not parse cached response %v for key %s", resp, key)}
}

// save caches the given Response if required with a ttl
// as we are putting the objects in the cache, if it's a TTL one, we need to manage the expiration on our own.
func save(ctx context.Context, path, key string, rsp *response, cache cache.TTLCache, maxAge time.Duration) {
	if !rsp.FromCache && rsp.Err == nil {
		// encode to a byte array on our side to avoid cache specific encoding / marshaling requirements
		bytes, err := rsp.encode()
		if err != nil {
			slog.Error("could not encode response", slog.String("key", key), log.ErrorAttr(err))
			observeCacheErr(ctx, path)
			return
		}
		if err := cache.SetTTL(ctx, key, bytes, maxAge); err != nil {
			slog.Error("could not cache response", slog.String("key", key), log.ErrorAttr(err))
			observeCacheErr(ctx, path)
			return
		}
		observeCacheAdd(ctx, path)
	}
}

// addResponseHeaders adds the appropriate headers according to the response conditions.
func addResponseHeaders(now int64, header http.Header, rsp *response, maxAge int64) {
	header.Set(HeaderETagHeader, rsp.Etag)
	header.Set(HeaderCacheControl, createCacheControlHeader(maxAge, now-rsp.LastValid))
	if rsp.Warning != "" && rsp.FromCache {
		header.Set(headerWarning, rsp.Warning)
	} else {
		delete(header, headerWarning)
	}
}

// extractRequestHeaders extracts the client request headers allowing the client some control over the cache.
func extractRequestHeaders(header string, minAge, maxFresh int64) *control {
	cfg := control{
		validators: make([]validator, 0),
	}

	wrn := make([]string, 0)

	for directive := range strings.SplitSeq(header, ",") {
		directive = strings.TrimSpace(directive)
		keyValue := strings.Split(directive, "=")
		headerKey := strings.ToLower(strings.TrimSpace(keyValue[0]))
		if len(keyValue) > 1 {
			keyValue[1] = strings.TrimSpace(keyValue[1])
		}
		switch headerKey {
		case headerCacheMaxAge:
			/**
			Indicates that the client is willing to accept a Response whose
			age is no greater than the specified time in seconds. Unless max-
			stale directive is also included, the client is not willing to
			accept a stale Response.
			*/
			value, ok := parseValue(keyValue)
			if !ok || value < 0 {
				slog.Debug("invalid value for header, defaulting to '0' ", slog.Any("value", keyValue))
				value = 0
			}
			value, adjusted := minThreshold(value, minAge)
			if adjusted {
				wrn = append(wrn, fmt.Sprintf("max-age=%d", minAge))
			}
			cfg.validators = append(cfg.validators, func(age, _ int64) (bool, validationContext) {
				return age <= value, maxAgeValidation
			})
		case controlMinFresh:
			/**
			Indicates that the client is willing to accept a Response whose
			freshness lifetime is no less than its current age plus the
			specified time in seconds. That is, the client wants a Response
			that will still be fresh for at least the specified number of
			seconds.
			*/
			value, ok := parseValue(keyValue)
			if !ok || value < 0 {
				slog.Debug("invalid value for header, defaulting to '0' ", slog.Any("value", keyValue))
				value = 0
			}
			value, adjusted := maxThreshold(value, maxFresh)
			if adjusted {
				wrn = append(wrn, fmt.Sprintf("min-fresh=%d", maxFresh))
			}
			cfg.validators = append(cfg.validators, func(age, maxAge int64) (bool, validationContext) {
				return maxAge-age >= value, minFreshValidation
			})
		case controlNoCache:
			/**
			return Response if entity has changed
			e.g. (304 Response if nothing has changed : 304 Not Modified)
			it SHOULD NOT include min-fresh, max-stale, or max-age.
			request should be accompanied by an ETag token
			*/
			wrn = append(wrn, fmt.Sprintf("max-age=%d", minAge))
			cfg.validators = append(cfg.validators, func(age, _ int64) (bool, validationContext) {
				return age <= minAge, maxAgeValidation
			})
		case controlNoStore:
			/**
			no storage whatsoever
			*/
			cfg.noCache = true
		case controlOnlyIfCached:
			/**
			return only if is in cache , otherwise 504
			*/
			cfg.forceCache = true
		case controlEmpty:
			// nothing to do here
		default:
			slog.Warn("unrecognised cache header", slog.String("header", directive))
		}
	}
	if len(wrn) > 0 {
		cfg.warning = strings.Join(wrn, ",")
	}

	return &cfg
}

func hasNoAgeConfig(minAge, maxFresh int64) bool {
	return minAge == 0 && maxFresh == 0
}

// isCacheableStatusCode reports whether statusCode is heuristically cacheable
// per RFC 9110 §15.1 (2xx/3xx subset). Zero is treated as http.StatusOK.
func isCacheableStatusCode(statusCode int) bool {
	switch statusCode {
	case 0,
		http.StatusOK,
		http.StatusNonAuthoritativeInfo,
		http.StatusNoContent,
		http.StatusPartialContent,
		http.StatusMultipleChoices,
		http.StatusMovedPermanently,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func generateETag(key []byte, t int) string {
	return fmt.Sprintf("%d-%d", crc32.ChecksumIEEE(key), t)
}

func createCacheControlHeader(ttl, lastValid int64) string {
	mAge := ttl - lastValid
	if mAge < 0 {
		return headerMustRevalidate
	}
	return fmt.Sprintf("%s=%d", headerCacheMaxAge, ttl-lastValid)
}

func minThreshold(value, threshold int64) (int64, bool) {
	if value < threshold {
		return threshold, true
	}
	return value, false
}

func maxThreshold(value, threshold int64) (int64, bool) {
	if threshold > 0 && value > threshold {
		return threshold, true
	}
	return value, false
}

func parseValue(keyValue []string) (int64, bool) {
	if len(keyValue) > 1 {
		value, err := strconv.ParseInt(keyValue[1], 10, 64)
		if err == nil {
			return value, true
		}
	}
	return 0, false
}
