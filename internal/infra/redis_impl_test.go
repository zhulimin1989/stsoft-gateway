//go:build integration

package infra

import (
	"context"
	"testing"
	"time"
)

// 集成测试，需要真实 Redis（docker compose up）
// 运行：go test ./internal/infra/ -tags=integration -v

func testRedisClient(t *testing.T) *GoRedisClient {
	t.Helper()
	client, err := NewGoRedisClient(RedisConfig{Addr: "localhost:6379"})
	if err != nil {
		t.Skipf("Redis not available: %v", err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

// 正常场景
func TestGoRedis_Ping(t *testing.T) {
	c := testRedisClient(t)
	if err := c.Ping(context.Background()); err != nil {
		t.Fatalf("ping failed: %v", err)
	}
}

func TestGoRedis_SetGet(t *testing.T) {
	c := testRedisClient(t)
	ctx := context.Background()

	err := c.Set(ctx, "test:setget", "hello", 10)
	if err != nil {
		t.Fatalf("set failed: %v", err)
	}

	val, err := c.Get(ctx, "test:setget")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if val != "hello" {
		t.Errorf("expected hello, got %s", val)
	}
}

func TestGoRedis_IncrDecr(t *testing.T) {
	c := testRedisClient(t)
	ctx := context.Background()

	// 清理
	c.Set(ctx, "test:incrdecr", "0", 10)

	v1, err := c.Incr(ctx, "test:incrdecr")
	if err != nil || v1 != 1 {
		t.Errorf("expected 1, got %d err=%v", v1, err)
	}

	v2, _ := c.Incr(ctx, "test:incrdecr")
	if v2 != 2 {
		t.Errorf("expected 2, got %d", v2)
	}

	v3, _ := c.Decr(ctx, "test:incrdecr")
	if v3 != 1 {
		t.Errorf("expected 1 after decr, got %d", v3)
	}
}

func TestGoRedis_Eval(t *testing.T) {
	c := testRedisClient(t)
	ctx := context.Background()

	result, err := c.Eval(ctx, `return redis.call('SET', KEYS[1], ARGV[1])`, []string{"test:eval"}, "luaval")
	if err != nil {
		t.Fatalf("eval failed: %v", err)
	}
	if result != "OK" {
		t.Errorf("expected OK, got %v", result)
	}

	val, _ := c.Get(ctx, "test:eval")
	if val != "luaval" {
		t.Errorf("expected luaval, got %s", val)
	}
}

// 异常场景
func TestGoRedis_GetNotExist(t *testing.T) {
	c := testRedisClient(t)
	ctx := context.Background()

	_, err := c.Get(ctx, "test:notexist:"+time.Now().String())
	if err != ErrRedisNil {
		t.Errorf("expected ErrRedisNil, got %v", err)
	}
}

func TestGoRedis_ConnectFail(t *testing.T) {
	_, err := NewGoRedisClient(RedisConfig{Addr: "localhost:1"})
	if err == nil {
		t.Error("expected connection error for invalid addr")
	}
}

// 边界场景
func TestGoRedis_SetWithTTL(t *testing.T) {
	c := testRedisClient(t)
	ctx := context.Background()

	err := c.Set(ctx, "test:ttl", "expire", 1)
	if err != nil {
		t.Fatalf("set failed: %v", err)
	}

	val, _ := c.Get(ctx, "test:ttl")
	if val != "expire" {
		t.Errorf("expected expire, got %s", val)
	}

	time.Sleep(1100 * time.Millisecond)

	_, err = c.Get(ctx, "test:ttl")
	if err != ErrRedisNil {
		t.Errorf("expected key expired (ErrRedisNil), got %v", err)
	}
}

func TestGoRedis_SetNoTTL(t *testing.T) {
	c := testRedisClient(t)
	ctx := context.Background()

	err := c.Set(ctx, "test:nottl", "persist", 0)
	if err != nil {
		t.Fatalf("set failed: %v", err)
	}

	val, _ := c.Get(ctx, "test:nottl")
	if val != "persist" {
		t.Errorf("expected persist, got %s", val)
	}
}

func TestGoRedis_Subscribe(t *testing.T) {
	c := testRedisClient(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	ch, err := c.Subscribe(ctx, "test:channel")
	if err != nil {
		t.Fatalf("subscribe failed: %v", err)
	}

	// 发布消息（用另一个客户端）
	pub, _ := NewGoRedisClient(RedisConfig{Addr: "localhost:6379"})
	defer pub.Close()

	go func() {
		time.Sleep(100 * time.Millisecond)
		pub.client.Publish(context.Background(), "test:channel", "hello-pubsub")
	}()

	select {
	case msg := <-ch:
		if msg != "hello-pubsub" {
			t.Errorf("expected hello-pubsub, got %s", msg)
		}
	case <-ctx.Done():
		t.Error("timeout waiting for pubsub message")
	}
}
