//go:build windows

package host

import (
	"bytes"
	"net"
	"sync"
	"testing"
	"time"
)

func TestVideoFrameQueuePublishAcquireAndDropOldest(t *testing.T) {
	q := newVideoFrameQueue(16)

	if data, _, ok := q.Acquire(); ok || data != nil {
		t.Fatalf("expected empty queue, got ok=%v len=%d", ok, len(data))
	}

	b1 := q.ProducerBuf()
	copy(b1, []byte("frame-1"))
	if dropped := q.Publish(7, 16*time.Millisecond, true); dropped {
		t.Fatalf("first publish must not drop")
	}

	b2 := q.ProducerBuf()
	copy(b2, []byte("frame-22"))
	if dropped := q.Publish(8, 17*time.Millisecond, false); !dropped {
		t.Fatalf("second publish while pending must report dropped=true")
	}

	got, dur, ok := q.Acquire()
	if !ok {
		t.Fatalf("expected frame from queue")
	}
	if !bytes.Equal(got, []byte("frame-22")) || dur != 17*time.Millisecond {
		t.Fatalf("got (%q, %v), want (%q, 17ms)", got, dur, "frame-22")
	}

	// Overwriting producer while consumer holds `got` must not mutate `got`.
	b3 := q.ProducerBuf()
	copy(b3, []byte("xxxxxxxx"))
	_ = q.Publish(8, 16*time.Millisecond, false)
	b4 := q.ProducerBuf()
	copy(b4, []byte("yyyyyyyy"))
	_ = q.Publish(8, 16*time.Millisecond, false)

	if !bytes.Equal(got, []byte("frame-22")) {
		t.Fatalf("consumer buffer mutated while in-flight: %q", got)
	}
}

func TestVideoFrameQueueGrowProducerBuf(t *testing.T) {
	q := newVideoFrameQueue(16)
	b1 := q.ProducerBuf()
	copy(b1, []byte("hello"))
	_ = q.Publish(5, 16*time.Millisecond, true)
	if !q.GrowProducerBuf(48) {
		t.Fatalf("expected first grow 16 -> 32 to succeed")
	}
	for i, s := range q.slots {
		if len(s) != 32 {
			t.Fatalf("slot[%d] len=%d, want 32", i, len(s))
		}
	}
	got, _, ok := q.Acquire()
	if !ok || !bytes.Equal(got, []byte("hello")) {
		t.Fatalf("pending frame corrupted across grow: ok=%v got=%q", ok, got)
	}
	if !q.GrowProducerBuf(48) {
		t.Fatalf("expected second grow 32 -> 48 to succeed")
	}
	for i, s := range q.slots {
		if len(s) != 48 {
			t.Fatalf("slot[%d] len=%d, want 48", i, len(s))
		}
	}
	if q.GrowProducerBuf(48) {
		t.Fatalf("expected grow at maxSize to return false")
	}
}

func TestVideoFrameQueueConcurrent(t *testing.T) {
	q := newVideoFrameQueue(32)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)

	go func() {
		defer wg.Done()
		for i := 0; i < 500; i++ {
			buf := q.ProducerBuf()
			buf[0] = byte(i)
			buf[1] = byte(i >> 8)
			q.Publish(2, 16*time.Millisecond, i%30 == 0)
		}
		close(done)
	}()

	go func() {
		defer wg.Done()
		for {
			select {
			case <-done:
				for {
					data, _, ok := q.Acquire()
					if !ok {
						return
					}
					if len(data) != 2 {
						t.Errorf("unexpected len=%d", len(data))
					}
				}
			case <-q.Notify():
				for {
					data, _, ok := q.Acquire()
					if !ok {
						break
					}
					if len(data) != 2 {
						t.Errorf("unexpected len=%d", len(data))
					}
				}
			}
		}
	}()

	wg.Wait()
}

func TestTunedUDPNet(t *testing.T) {
	tn, err := newTunedUDPNet(udpSocketBufferBytes)
	if err != nil {
		t.Fatalf("newTunedUDPNet failed: %v", err)
	}
	uc, err := tn.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP failed: %v", err)
	}
	_ = uc.Close()

	pc, err := tn.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket failed: %v", err)
	}
	_ = pc.Close()
}
