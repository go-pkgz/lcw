package eventbus

import (
	"context"
	"io"
	"math/rand"
	"net"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewRedisPubSub_Error(t *testing.T) {
	redisPubSub, err := NewRedisPubSub("127.0.0.1:99999", "test")
	require.Error(t, err)
	require.Nil(t, redisPubSub)
}

func TestRedisPubSub(t *testing.T) {
	if _, ok := os.LookupEnv("ENABLE_REDIS_TESTS"); !ok {
		t.Skip("ENABLE_REDIS_TESTS env variable is not set, not expecting Redis to be ready at 127.0.0.1:6379")
	}

	//nolint:gosec // not used for security	purpose
	channel := "lcw-test-" + strconv.Itoa(rand.Intn(1000000))
	redisPubSub, err := NewRedisPubSub("127.0.0.1:6379", channel)
	require.NoError(t, err)
	require.NotNil(t, redisPubSub)
	closeBus := sync.OnceValue(redisPubSub.Close) // a second Close panics
	defer func() { _ = closeBus() }()

	received := make(chan [2]string, 10)
	require.NoError(t, redisPubSub.Subscribe(func(fromID, key string) {
		received <- [2]string{fromID, key}
	}))

	// a second key makes a duplicate delivery of the first visible
	for _, key := range []string{"$test$key$", "next"} {
		require.NoError(t, redisPubSub.Publish("test_fromID", key))
		select {
		case msg := <-received:
			assert.Equal(t, [2]string{"test_fromID", key}, msg)
		case <-time.After(5 * time.Second):
			t.Fatalf("no message for key %q", key)
		}
	}
	assert.NoError(t, closeBus())
	assert.Empty(t, received, "each message delivered once")
}

func TestRedisPubSub_ConnectionLost(t *testing.T) {
	srv := miniredis.RunT(t)
	addr := srv.Addr()
	bus, err := NewRedisPubSub(addr, "test")
	require.NoError(t, err)
	var dials atomic.Int32
	var ready atomic.Bool // miniredis accepts connections before it knows the commands
	dial := bus.client.Options().Dialer
	bus.client.Options().Dialer = func(ctx context.Context, network, address string) (net.Conn, error) {
		dials.Add(1)
		if !ready.Load() {
			return nil, &net.OpError{Op: "dial", Net: network, Err: os.ErrDeadlineExceeded}
		}
		return dial(ctx, network, address)
	}
	received := make(chan string, 1000)
	require.NoError(t, bus.Subscribe(func(fromID, key string) { received <- fromID + " " + key }))

	start := time.Now()
	srv.Close()
	time.Sleep(time.Second)
	assert.Less(t, float64(dials.Load()), 50*time.Since(start).Seconds(), "more than 50 dials per second")

	require.NoError(t, srv.StartAddr(addr))
	ready.Store(true)
	require.Eventually(t, func() bool {
		return bus.Publish("id", "a$key") == nil && len(received) > 0
	}, 20*time.Second, 50*time.Millisecond, "no message after Redis came back")
	assert.Equal(t, "id a$key", <-received)
	require.NoError(t, bus.Close())
}

// timeoutConn fails the given number of reads as a connection does when nothing arrives in time
type timeoutConn struct {
	net.Conn
	timeouts *atomic.Int32
}

func (c timeoutConn) Read(b []byte) (int, error) {
	if c.timeouts.Add(-1) >= 0 {
		return 0, &net.OpError{Op: "read", Net: "tcp", Err: os.ErrDeadlineExceeded}
	}
	return c.Conn.Read(b)
}

func TestRedisPubSub_NoPauseAfterReadTimeout(t *testing.T) {
	srv := miniredis.RunT(t)
	var timeouts atomic.Int32
	client := redis.NewClient(&redis.Options{Addr: srv.Addr(), Protocol: 2,
		Dialer: func(ctx context.Context, network, address string) (net.Conn, error) {
			conn, err := (&net.Dialer{}).DialContext(ctx, network, address)
			return timeoutConn{Conn: conn, timeouts: &timeouts}, err
		}})
	pubSub := client.Subscribe(context.Background(), "test")
	_, err := pubSub.Receive(context.Background())
	require.NoError(t, err)
	bus := &RedisPubSub{client: client, pubSub: pubSub, channel: "test", done: make(chan struct{})}
	defer func() { assert.NoError(t, bus.Close()) }()

	timeouts.Store(200) // 20 seconds with a pause after each
	received := make(chan string, 1)
	require.NoError(t, bus.Subscribe(func(fromID, key string) { received <- fromID + " " + key }))
	srv.Publish("test", "id$key")
	select {
	case msg := <-received:
		assert.Equal(t, "id key", msg)
	case <-time.After(5 * time.Second):
		t.Fatal("no message after the read timeouts")
	}
}

// go-redis dropped a RESP3 message if the connection had delivered only a part of its first bytes
func TestRedisPubSub_MessageInPieces(t *testing.T) {
	srv := miniredis.RunT(t)
	proxy, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer proxy.Close()
	go func() { // passes the replies of the server on in pieces of 12 bytes
		for {
			client, err := proxy.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", srv.Addr())
			if err != nil {
				_ = client.Close()
				return
			}
			go func() {
				_, _ = io.Copy(server, client)
				_ = server.Close()
			}()
			go func() {
				defer client.Close()
				buf := make([]byte, 12)
				for {
					n, err := server.Read(buf)
					if err != nil {
						return
					}
					if _, err := client.Write(buf[:n]); err != nil {
						return
					}
					time.Sleep(time.Millisecond)
				}
			}()
		}
	}()

	received := make(chan string, 10)
	subscribed := make(chan error, 1)
	go func() { // waits for the first message, the one that confirms the subscription
		bus, err := NewRedisPubSub(proxy.Addr().String(), "test")
		if err == nil {
			t.Cleanup(func() { _ = bus.Close() })
			err = bus.Subscribe(func(fromID, key string) { received <- fromID + " " + key })
		}
		subscribed <- err
	}()
	select {
	case err := <-subscribed:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("no confirmation of the subscription")
	}
	for _, key := range []string{"key1", "key2", "key3"} {
		srv.Publish("test", "id$"+key)
		select {
		case msg := <-received:
			assert.Equal(t, "id "+key, msg)
		case <-time.After(2 * time.Second):
			t.Errorf("no message for %s", key)
		}
	}
}
