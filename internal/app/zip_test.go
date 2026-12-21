package app

import (
	"bytes"
	"encoding/json"
	"math/rand"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestZippedFrames(t *testing.T) {
	text := []byte(strings.Repeat("some output of an agent\r\n", 5000))
	z, ok := zippedFrame(frameSnapshot, text)
	if !ok || len(z) > len(text)/5 {
		t.Fatalf("%d bytes became %d", len(text), len(z))
	}
	typ, got, err := unzipFrame(z, nil)
	if err != nil || typ != frameSnapshot || !bytes.Equal(got, text) {
		t.Fatalf("back: type %d, %d bytes, %v", typ, len(got), err)
	}
	if _, ok := zippedFrame(frameOutput, []byte("a key's echo")); ok {
		t.Error("a small frame was compressed")
	}
	noise := make([]byte, 4096)
	rand.New(rand.NewSource(1)).Read(noise)
	if _, ok := zippedFrame(frameOutput, noise); ok {
		t.Error("a frame that does not shrink was sent compressed")
	}
	if _, err := unzip(appendZipped(nil, text), nil, len(text)-1); err == nil {
		t.Error("more than the limit was uncompressed")
	}
	for _, bad := range [][]byte{nil, {byte(frameZipped), 1}, {byte(frameOutput), 0xff, 0xff}, z[:len(z)/2]} {
		if _, _, err := unzipFrame(bad, nil); err == nil {
			t.Errorf("%d bad bytes were taken", len(bad))
		}
	}
}

// Frames compressed and not are read in turn into one buffer.
func TestAttachmentReadsZippedFrames(t *testing.T) {
	server, client := net.Pipe()
	defer client.Close()
	cl := newHostClient(server)
	cl.zip = true
	var want []hostFrame
	for i := range 40 {
		f := hostFrame{typ: frameOutput, payload: bytes.Repeat([]byte{byte('a' + i%26)}, 1+i*i*400)}
		want = append(want, f)
	}
	go cl.writeLoop()
	defer cl.close()
	go func() {
		for _, f := range want {
			for !cl.send(f) {
				time.Sleep(time.Millisecond)
			}
		}
	}()
	a := newAttachment(nil, "x", client, 80, 24)
	var buf frameBuffer
	var all, got []byte
	for _, f := range want {
		all = append(all, f.payload...)
	}
	for len(got) < len(all) { // small ones may come joined
		typ, p, err := a.readFrameInto(&buf)
		if err != nil || typ != frameOutput {
			t.Fatalf("frame of type %d after %d bytes: %v", typ, len(got), err)
		}
		got = append(got, p...)
	}
	if !bytes.Equal(got, all) {
		t.Fatal("the output came back different")
	}
}

// A host's server sends what it has with each change; one from before, or a
// client from before, goes on with the empty events.
func TestHostPushesItsState(t *testing.T) {
	t.Setenv("LAM_SOCKET_DIR", shortTempDir(t))
	sock := otherServer(t)
	l := newRemoteLink("box", sock, func() {})
	defer l.Close()
	go l.supervise()
	has := func(name string) bool {
		st := l.lastPushed()
		return st != nil && slices.ContainsFunc(st.Sessions, func(s sessionInfo) bool { return s.ref() == sessionRef{Host: "box", Name: name} })
	}
	waitUntil(t, "the first push", func() bool { return l.lastPushed() != nil })
	if err := l.Create("work", t.TempDir(), "sleep 60"); err != nil {
		t.Fatal(err)
	}
	defer killAndWait(t, l.lamClient, "work")
	waitUntil(t, "the new session pushed", func() bool { return has("work") })
	if err := l.SetLayouts([]*savedPane{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the splits pushed", func() bool { st := l.lastPushed(); return st != nil && st.Layouts.Known })

	conn, err := net.Dial("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if err := writeFrame(conn, reqWatch, nil); err != nil {
		t.Fatal(err)
	}
	if typ, payload, err := readRawFrame(conn); err != nil || answer(typ) != answerEvent || len(payload) != 0 {
		t.Fatalf("an older client got frame %d with %d bytes, %v", typ, len(payload), err)
	}
	if l.readPushed(nil) != nil || l.readPushed([]byte("junk")) != nil {
		t.Error("an event with no state gave one")
	}
}

// A push holds until the host is asked later than it came.
func TestAnswersReplaceOlderPushes(t *testing.T) {
	l := newRemoteLink("box", "", func() {})
	a, b := &pushedState{}, &pushedState{}
	l.asked(time.Now(), a)
	if l.lastPushed() != nil {
		t.Error("the answers of a host that pushes nothing were kept")
	}
	before := time.Now().Add(-time.Second)
	l.setPushed(a)
	if l.asked(before, b); l.lastPushed() != a {
		t.Error("an answer asked for before the push replaced it")
	}
	if l.asked(time.Now().Add(time.Second), b); l.lastPushed() != b {
		t.Error("a later answer did not replace the push")
	}
}

// A server that is stopping sends no list: its sessions are not gone for good.
func TestStoppingServerSendsNoState(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	s := &lamServer{sessions: map[*hostSession]struct{}{}, phase: serverServing}
	data, err := unzip(s.stateEvent(), nil, maxFramePayload)
	var st pushedState
	if err != nil || json.Unmarshal(data, &st) != nil {
		t.Fatalf("no state from a serving server: %v", err)
	}
	for _, phase := range []serverPhase{serverHandingOff, serverStopping} {
		s.phase = phase
		if s.stateEvent() != nil {
			t.Errorf("a state in phase %d", phase)
		}
	}
}
