package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const someID = "0123456789abcdef0123456789abcdef"

func subscribeFrame(id, kind, token string, sandbox bool) []byte {
	body, _ := json.Marshal(subscription{ID: id, Kind: kind, Token: token, Sandbox: sandbox})
	return append([]byte{frameSubscribe}, body...)
}

func pushTo(id, notice string) []byte {
	body, _ := json.Marshal(pushRequest{Subscription: id, Notice: notice})
	return append([]byte{framePush}, body...)
}

func relayWith(t *testing.T, p pushSender) string {
	t.Helper()
	server := httptest.NewServer(newRelay(p).handler())
	t.Cleanup(server.Close)
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func expectAsked(t *testing.T, calls chan asked) asked {
	t.Helper()
	select {
	case got := <-calls:
		return got
	case <-time.After(2 * time.Second):
		t.Fatal("Apple was never asked")
		return asked{}
	}
}

func expectNotAsked(t *testing.T, calls chan asked) {
	t.Helper()
	select {
	case got := <-calls:
		t.Fatalf("Apple was asked %+v", got)
	case <-time.After(200 * time.Millisecond):
	}
}

func TestAMacNotifiesAPhoneByItsSubscription(t *testing.T) {
	p, calls := apple(t)
	base := relayWith(t, p)
	phone := dial(t, base, "phone")
	phone.expect([]byte{frameOffline})
	phone.send(subscribeFrame(someID, "alert", someToken, true))
	phone.expect(append([]byte{frameSaved}, someID...))

	mac := dial(t, base, "mac")
	mac.expect(numbered(frameJoined, 1, nil))
	mac.send(pushTo(someID, "waiting"))
	got := expectAsked(t, calls)
	if got.path != "/sandbox/3/device/"+someToken || !strings.Contains(got.body, notices["waiting"]) {
		t.Fatalf("asked %+v", got)
	}
}

func TestAPhoneStopsItsNotificationsWithTheMacAway(t *testing.T) {
	p, calls := apple(t)
	base := relayWith(t, p)
	phone := dial(t, base, "phone")
	phone.expect([]byte{frameOffline})
	phone.send(subscribeFrame(someID, "alert", someToken, false))
	phone.expect(append([]byte{frameSaved}, someID...))
	phone.send(append([]byte{frameUnsubscribe}, someID...))
	phone.expect(append([]byte{frameSaved}, someID...))

	mac := dial(t, base, "mac")
	mac.expect(numbered(frameJoined, 1, nil))
	mac.send(pushTo(someID, "waiting"))
	mac.expect(append([]byte{frameGone}, someID...))
	expectNotAsked(t, calls)
}

func TestAMacStopsNotifyingAPhoneItRemoved(t *testing.T) {
	p, calls := apple(t)
	base := relayWith(t, p)
	phone := dial(t, base, "phone")
	phone.expect([]byte{frameOffline})
	phone.send(subscribeFrame(someID, "alert", someToken, false))
	phone.expect(append([]byte{frameSaved}, someID...))
	phone.conn.CloseNow()

	mac := dial(t, base, "mac")
	mac.send(append([]byte{frameUnsubscribe}, someID...))
	mac.expect(append([]byte{frameSaved}, someID...))
	mac.send(pushTo(someID, "done"))
	mac.expect(append([]byte{frameGone}, someID...))
	expectNotAsked(t, calls)
}

func TestASubscriptionIsOnlyForItsRoom(t *testing.T) {
	subs, err := openSubscriptions(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := subs.put(someRoom, subscribeFrame(someID, "alert", someToken, false)[1:]); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := subs.find(strings.Repeat("f", 64), someID); found {
		t.Fatal("found in another room")
	}
	if sub, found, _ := subs.find(someRoom, someID); !found || sub.Token != someToken {
		t.Fatalf("got %+v %v", sub, found)
	}
}

func TestOnlyKeepsWhatAPhoneWouldSave(t *testing.T) {
	subs, _ := openSubscriptions(":memory:")
	for _, bad := range [][]byte{
		subscribeFrame("short", "alert", someToken, false),
		subscribeFrame(someID, "anything", someToken, false),
		subscribeFrame(someID, "alert", "not hex", false),
		[]byte("not json"),
	} {
		if _, err := subs.put(someRoom, bad[1:]); err == nil {
			t.Fatalf("kept %s", bad)
		}
	}
}

func TestARoomHoldsOnlySoMany(t *testing.T) {
	subs, _ := openSubscriptions(":memory:")
	for i := range maxSubscriptions {
		id := strings.Repeat("0", 30) + string("0123456789abcdef"[i/16]) + string("0123456789abcdef"[i%16])
		if _, err := subs.put(someRoom, subscribeFrame(id, "alert", someToken, false)[1:]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := subs.put(someRoom, subscribeFrame(strings.Repeat("f", 32), "alert", someToken, false)[1:]); err == nil {
		t.Fatal("kept one more than a room holds")
	}
	// Renewing one already there still works when the room is full.
	if _, err := subs.put(someRoom, subscribeFrame(strings.Repeat("0", 32), "alert", someToken, true)[1:]); err != nil {
		t.Fatal(err)
	}
}

func TestATokenAppleDroppedIsForgotten(t *testing.T) {
	p, calls := apple(t)
	// Apple says the app was deleted from the phone.
	p.production = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls <- asked{path: r.URL.Path}
		w.WriteHeader(http.StatusGone)
		w.Write([]byte(`{"reason":"Unregistered"}`))
	})).URL
	base := relayWith(t, p)
	phone := dial(t, base, "phone")
	phone.expect([]byte{frameOffline})
	phone.send(subscribeFrame(someID, "alert", someToken, false))
	phone.expect(append([]byte{frameSaved}, someID...))
	phone.conn.CloseNow()

	mac := dial(t, base, "mac")
	mac.send(pushTo(someID, "waiting"))
	expectAsked(t, calls)
	mac.expect(append([]byte{frameGone}, someID...))
	mac.send(pushTo(someID, "waiting"))
	mac.expect(append([]byte{frameGone}, someID...))
	expectNotAsked(t, calls)
}

func TestALiveActivityPushNeedsAnActivitySubscription(t *testing.T) {
	p, calls := apple(t)
	base := relayWith(t, p)
	phone := dial(t, base, "phone")
	phone.expect([]byte{frameOffline})
	phone.send(subscribeFrame(someID, "alert", someToken, false))
	phone.expect(append([]byte{frameSaved}, someID...))

	mac := dial(t, base, "mac")
	mac.expect(numbered(frameJoined, 1, nil))
	body, _ := json.Marshal(pushRequest{Subscription: someID, Activity: "update", Waiting: 1})
	mac.send(append([]byte{framePush}, body...))
	expectNotAsked(t, calls)
}
