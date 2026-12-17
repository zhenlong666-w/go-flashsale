package ratelimit

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"
)

// Zero permits the request; a positive value is the wait until the next window (ms).
// A rejected request does not increment the counter or extend its lifetime.
var fixedWindow = redis.NewScript(`
local current = redis.call('GET', KEYS[1])
if not current then
    redis.call('SET', KEYS[1], 1, 'PX', ARGV[2])
    return 0
end
if tonumber(current) < tonumber(ARGV[1]) then
    redis.call('INCR', KEYS[1])
    return 0
end
return math.max(1, redis.call('PTTL', KEYS[1]))
`)

type Redis struct {
	client   *redis.Client
	key      []string
	limit    int
	windowMS int64
}

// Instances sharing this Redis key must use the same positive limit and window.
func NewRedis(client *redis.Client, key string, limit int, window time.Duration) *Redis {
	return &Redis{client: client, key: []string{key}, limit: limit, windowMS: window.Milliseconds()}
}

func (r *Redis) RetryAfter(ctx context.Context) (time.Duration, error) {
	ms, err := fixedWindow.Run(ctx, r.client, r.key, r.limit, r.windowMS).Int64()
	return time.Duration(ms) * time.Millisecond, err
}

// KeyedRedis shares the same fixed-window script, with a separate counter per
// address or visitor. The prefix is chosen by the application, not the caller.
type KeyedRedis struct {
	client   *redis.Client
	prefix   string
	limit    int
	windowMS int64
}

func NewKeyedRedis(client *redis.Client, prefix string, limit int, window time.Duration) *KeyedRedis {
	return &KeyedRedis{client: client, prefix: prefix, limit: limit, windowMS: window.Milliseconds()}
}

func (r *KeyedRedis) RetryAfter(ctx context.Context, key string) (time.Duration, error) {
	ms, err := fixedWindow.Run(ctx, r.client, []string{r.prefix + key}, r.limit, r.windowMS).Int64()
	return time.Duration(ms) * time.Millisecond, err
}
