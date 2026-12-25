package eventbus

import (
	"context"
	"errors"
	"math/rand"
	"net"
	"os"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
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
	var called []string
	assert.Nil(t, redisPubSub.Subscribe(func(fromID, key string) {
		called = append(called, fromID, key)
	}))
	assert.NoError(t, redisPubSub.Publish("test_fromID", "$test$key$"))
	// Sleep which waits for Subscribe goroutine to pick up published changes
	time.Sleep(time.Second)
	assert.NoError(t, redisPubSub.Close())
	assert.Equal(t, []string{"test_fromID", "$test$key$"}, called)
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
			return nil, errors.New("connection refused")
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
