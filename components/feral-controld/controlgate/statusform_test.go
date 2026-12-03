package controlgate_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"go.uber.org/zap"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
	"github.com/feral-file/ffos-user/components/feral-controld/control"
	"github.com/feral-file/ffos-user/components/feral-controld/controlgate"
	"github.com/feral-file/ffos-user/components/feral-controld/relaywire"
	"github.com/feral-file/ffos-user/components/feral-controld/statusform"
)

// feral-file#3597 step 2: one published player_status, two forms. A
// controller that opted in with setStatusForm gets the summary form in its
// sealed copy, and so does every controller when the full body is too large
// for a sealed notification; every other sealed copy, and every plaintext
// copy, gets the body as published.

// oversizeStatus is a full body just past what one sealed notification
// carries, with the same summary as fullStatus.
func oversizeStatus() string {
	pad := strings.Repeat("t", statusform.MaxSealedNotificationBodyBytes)
	return strings.Replace(fullStatus, `{"id":"a","source":""}],"mediaHealth"`, `{"id":"a","title":"`+pad+`","source":""}],"mediaHealth"`, 1)
}

// A full body too large for a sealed notification goes to every sealed copy
// in the summary form (that copy could not be delivered otherwise), opted in
// or not; plaintext copies keep it as published, because plaintext has no
// device-side bound and a released app reading it must keep its list.
func TestOversizeStatusSealedSummaryPlaintextFull(t *testing.T) {
	r := newV2Rig(t)
	owner := enrollOwner(t, r.g, r.a)
	keys := map[string][]byte{owner.ctl: owner.nkFrom(t, r.g)}
	forms := statusform.NewRegistry(nil) // nobody opted in
	fr := &fakeRelayer{}
	wr := controlgate.WrapRelayer(fr, r.a, zap.NewNop())
	wr.Forms = forms
	big := oversizeStatus()
	if len(big) <= statusform.MaxSealedNotificationBodyBytes {
		t.Fatalf("test body %d is not oversize", len(big))
	}
	_ = wr.Send(context.Background(), map[string]any{"type": "notification", "notification_type": "player_status", "message": json.RawMessage(big), "persist_record_count": 1})
	bodies, plain := sealedBodies(t, fr.sent, keys)
	assertJSON(t, "sealed copy", bodies[owner.ctl], summaryStatus)
	if len(plain) != 1 || len(plain[0]) != len(big) {
		t.Fatalf("plaintext copy changed: %d copies", len(plain))
	}

	// Relay v2 likewise.
	r.adapter.SetStatusForms(forms)
	p := newFakePeer()
	s := owner.build(control.OpCmd, "getDeviceStatus", `{}`, "")
	if reply := owner.open(s, r.cast(t, p, s.cast)); !reply.OK {
		t.Fatalf("bind: %+v", reply)
	}
	r.adapter.Publish("player_status", json.RawMessage(big), true)
	assertJSON(t, "v2 copy", string(openNotification(t, p.next(t), owner, keys[owner.ctl]).Body), summaryStatus)
}

// bigReply answers every command with a result of exactly n bytes of JSON.
type bigReply struct{ n int }

func (b bigReply) Process(context.Context, commands.Command) (any, error) {
	const head, tail = `{"message":"`, `"}`
	return json.RawMessage(head + strings.Repeat("a", b.n-len(head)-len(tail)) + tail), nil
}

// statusform.MaxSealedReplyBodyBytes is what one sealed reply (JWS inside
// JWE) can carry inside one relay v2 message: a reply at the bound wires
// within relaywire.MaxMessageBytes.
func TestSealedReplyAtBoundFitsOneMessage(t *testing.T) {
	a, _ := newAuthority(t)
	g := controlgate.New(a, bigReply{n: statusform.MaxSealedReplyBodyBytes}, zap.NewNop())
	owner := enrollOwner(t, g, a)
	s := owner.build(control.OpCmd, "checkStatus", `{}`, "")
	wire, perr := g.HandleEnvelope(context.Background(), s.body, control.Origin{Route: control.RouteLAN, Known: true})
	if perr != nil {
		t.Fatal(perr)
	}
	b, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if reply := owner.open(s, b); !reply.OK {
		t.Fatalf("reply not ok: %+v", reply)
	}
	if len(b) > relaywire.MaxMessageBytes {
		t.Fatalf("a reply at the bound wires to %d bytes, over the %d message cap", len(b), relaywire.MaxMessageBytes)
	}
}

const fullStatus = `{"index":0,"items":[{"id":"a","source":""}],"mediaHealth":[{"state":"ok"}],"playlist":{},"playlistSummary":{"id":"p","itemCount":1,"itemsDigest":"d","healthRevision":1},"currentItem":{"id":"a","source":""}}`
const summaryStatus = `{"index":0,"playlistSummary":{"id":"p","itemCount":1,"itemsDigest":"d","healthRevision":1},"currentItem":{"id":"a","source":""}}`

func sealedBodies(t *testing.T, msgs []json.RawMessage, keys map[string][]byte) (bodies map[string]string, plain []string) {
	t.Helper()
	bodies = map[string]string{}
	for _, m := range msgs {
		var n struct {
			NotificationType string          `json:"notification_type"`
			Message          json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal(m, &n); err != nil {
			t.Fatal(err)
		}
		if n.NotificationType != "sealed" {
			plain = append(plain, string(n.Message))
			continue
		}
		var s control.Sealed
		if err := json.Unmarshal(n.Message, &s); err != nil {
			t.Fatal(err)
		}
		claims, err := control.OpenNotification(s.JWE, s.Ctl, keys[s.Ctl])
		if err != nil {
			t.Fatal(err)
		}
		bodies[s.Ctl] = string(claims.Body)
	}
	return bodies, plain
}

func TestStatusFormOnSealingWrappers(t *testing.T) {
	r := newV2Rig(t)
	owner := enrollOwner(t, r.g, r.a)
	cli := addController(t, r, r.g, owner)
	keys := map[string][]byte{owner.ctl: owner.nkFrom(t, r.g), cli.ctl: cli.nkFrom(t, r.g)}

	forms := statusform.NewRegistry(nil)
	fr, fw := &fakeRelayer{}, &fakeWS{}
	wr := controlgate.WrapRelayer(fr, r.a, zap.NewNop())
	wr.Forms = forms
	ww := controlgate.WrapWS(fw, r.a, zap.NewNop())
	ww.Forms = forms
	note := func(typ string) map[string]any {
		return map[string]any{"type": "notification", "notification_type": typ, "message": json.RawMessage(fullStatus), "persist_record_count": 1}
	}

	// Nobody opted in: every copy is the body as published.
	_ = wr.Send(context.Background(), note("player_status"))
	bodies, plain := sealedBodies(t, fr.sent, keys)
	if len(bodies) != 2 || bodies[owner.ctl] != bodies[cli.ctl] || len(plain) != 1 {
		t.Fatalf("no opt-in: sealed %v plain %d", bodies, len(plain))
	}

	forms.Set(cli.ctl, statusform.FormSummary)
	for name, sent := range map[string]func() []json.RawMessage{
		"relayer": func() []json.RawMessage {
			fr.sent = nil
			_ = wr.Send(context.Background(), note("player_status"))
			return fr.sent
		},
		"ws": func() []json.RawMessage { fw.sent = nil; _ = ww.SendAll(note("player_status")); return fw.sent },
	} {
		bodies, plain := sealedBodies(t, sent(), keys)
		assertJSON(t, name+" owner", bodies[owner.ctl], fullStatus)
		assertJSON(t, name+" opted-in controller", bodies[cli.ctl], summaryStatus)
		for _, p := range plain {
			assertJSON(t, name+" plaintext", p, fullStatus)
		}
	}

	// Only player_status has a summary form.
	fr.sent = nil
	_ = wr.Send(context.Background(), note("device_status"))
	bodies, _ = sealedBodies(t, fr.sent, keys)
	assertJSON(t, "device_status", bodies[cli.ctl], fullStatus)

	// "full" cancels.
	forms.Set(cli.ctl, statusform.FormFull)
	fr.sent = nil
	_ = wr.Send(context.Background(), note("player_status"))
	bodies, _ = sealedBodies(t, fr.sent, keys)
	assertJSON(t, "after full", bodies[cli.ctl], fullStatus)
}

func TestV2StatusFormPerController(t *testing.T) {
	r := newV2Rig(t)
	forms := statusform.NewRegistry(nil)
	r.adapter.SetStatusForms(forms)
	owner := enrollOwner(t, r.g, r.a)
	cli := addController(t, r, r.g, owner)
	ownerNK, cliNK := owner.nkFrom(t, r.g), cli.nkFrom(t, r.g)
	p, q := newFakePeer(), newFakePeer()
	for _, c := range []struct {
		c *client
		p *fakePeer
	}{{owner, p}, {cli, q}} {
		s := c.c.build(control.OpCmd, "getDeviceStatus", `{}`, "")
		if reply := c.c.open(s, r.cast(t, c.p, s.cast)); !reply.OK {
			t.Fatalf("bind: %+v", reply)
		}
	}
	forms.Set(cli.ctl, statusform.FormSummary)

	r.adapter.Publish("player_status", json.RawMessage(fullStatus), true)
	assertJSON(t, "owner", string(openNotification(t, p.next(t), owner, ownerNK).Body), fullStatus)
	assertJSON(t, "opted-in controller", string(openNotification(t, q.next(t), cli, cliNK).Body), summaryStatus)

	// A binding made later is sent the newest snapshot in its own form.
	q2 := newFakePeer()
	s := cli.build(control.OpCmd, "getDeviceStatus", `{}`, "")
	if reply := cli.open(s, r.cast(t, q2, s.cast)); !reply.OK {
		t.Fatalf("second binding: %+v", reply)
	}
	assertJSON(t, "snapshot for a new binding", string(openNotification(t, q2.next(t), cli, cliNK).Body), summaryStatus)

	// Lapsing back to full takes effect on the next copy.
	forms.Set(cli.ctl, statusform.FormFull)
	changed := `{"index":1,"items":[],"playlistSummary":null}`
	r.adapter.Publish("player_status", json.RawMessage(changed), true)
	_ = p.next(t)
	assertJSON(t, "after full", string(openNotification(t, q.next(t), cli, cliNK).Body), changed)
}

func assertJSON(t *testing.T, name, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("%s: %v (%s)", name, err, got)
	}
	_ = json.Unmarshal([]byte(want), &w)
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if string(gb) != string(wb) {
		t.Fatalf("%s:\n got %s\nwant %s", name, gb, wb)
	}
}
