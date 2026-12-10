package websocket

import (
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	fws "github.com/fasthttp/websocket"
	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/websocket/v2"
)

func startHub(t *testing.T) (*Hub, string) {
	t.Helper()
	hub := NewHub()
	go hub.Run()
	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Get("/ws/:orderId", websocket.New(TrackDeliveryHandler(hub)))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if err := app.Listener(ln); err != nil {
			t.Logf("listener: %v", err)
		}
	}()
	t.Cleanup(func() {
		if err := app.Shutdown(); err != nil {
			t.Logf("shutdown: %v", err)
		}
	})
	return hub, "ws://" + ln.Addr().String() + "/ws/"
}

func dial(t *testing.T, url string) *fws.Conn {
	t.Helper()
	c, _, err := fws.DefaultDialer.Dial(url, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// Phones joining while the rider's position is being sent used to get two
// writes at once on one connection, which panics and stops the server.
func TestHubJoinWhileSending(t *testing.T) {
	hub, url := startHub(t)
	stop := make(chan struct{})
	var sent sync.WaitGroup
	sent.Add(1)
	go func() {
		defer sent.Done()
		for {
			select {
			case <-stop:
				return
			default:
				hub.BroadcastLocation(&LocationUpdate{OrderID: "ORD1", Lat: 24.7, Lng: 46.6})
			}
		}
	}()
	for i := 0; i < 30; i++ {
		c := dial(t, url+"ORD1")
		if err := c.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		var hello map[string]any
		if err := c.ReadJSON(&hello); err != nil {
			t.Fatalf("phone %d: greeting: %v", i, err)
		}
		if hello["type"] != "connected" {
			t.Fatalf("phone %d: first message = %v, want the greeting", i, hello)
		}
		var u LocationUpdate
		if err := c.ReadJSON(&u); err != nil {
			t.Fatalf("phone %d: update: %v", i, err)
		}
	}
	close(stop)
	sent.Wait()
}

// A phone that stops reading is dropped, and the others keep getting
// updates.
func TestHubDropsStuckPhone(t *testing.T) {
	hub, url := startHub(t)
	stuck := dial(t, url+"ORD2")
	live := dial(t, url+"ORD3")
	for _, c := range []*fws.Conn{stuck, live} {
		var hello map[string]any
		if err := c.ReadJSON(&hello); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, func() bool { return hub.GetTotalConnections() == 2 })

	// Fill the stuck phone's buffers; it never reads.
	big := fmt.Sprintf("%0500000d", 0)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 200; i++ {
			hub.BroadcastLocation(&LocationUpdate{OrderID: "ORD2", Status: big})
		}
		hub.BroadcastLocation(&LocationUpdate{OrderID: "ORD3", Status: "picked_up"})
	}()

	if err := live.SetReadDeadline(time.Now().Add(20 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var u LocationUpdate
	if err := live.ReadJSON(&u); err != nil {
		t.Fatalf("the other phone got nothing: %v", err)
	}
	if u.Status != "picked_up" {
		t.Fatalf("status = %q", u.Status)
	}
	<-done
	waitFor(t, func() bool { return hub.GetActiveConnections("ORD2") == 0 })
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}
