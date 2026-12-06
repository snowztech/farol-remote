package main

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestAPhoneThatSubscribedIsNotifiedByItsID(t *testing.T) {
	frame := pushFrame(pushTarget{Subscription: "a1"}, session{ID: "s", Name: "Fix it", Status: "waiting"})
	var request map[string]string
	json.Unmarshal(frame[1:], &request)
	if frame[0] != framePush || request["subscription"] != "a1" || request["notice"] != "waiting" {
		t.Fatalf("asked %s", frame)
	}
	if _, hasToken := request["token"]; hasToken {
		t.Fatalf("a subscribed phone's push carries a token: %s", frame)
	}
	if pushFrame(pushTarget{}, session{Status: "done"}) != nil {
		t.Fatal("pushed to a phone that ended its notifications")
	}
	activity := activityFrame(nil, "c3", false, "update", false, activityState{waiting: 1})
	var update map[string]any
	json.Unmarshal(activity[1:], &update)
	if update["subscription"] != "c3" || update["token"] != nil {
		t.Fatalf("activity %s", activity)
	}
}

func TestForgettingAPhoneEndsItsSubscriptionsAtTheRelay(t *testing.T) {
	b := newBench(t)
	s := b.host.store
	phone := []byte("phone")
	other := []byte("other")
	s.savePushTarget(pushTarget{Device: phone, Subscription: "a1", StartsSubscription: "b2"})
	s.savePushTarget(pushTarget{Device: other, Subscription: "x9"})
	s.saveActivityTargets([]activityTarget{{Device: phone, Subscription: "c3"}})
	if err := s.forget(phone); err != nil {
		t.Fatal(err)
	}
	if got := s.unsubscribing(); !slices.Equal(got, []string{"a1", "b2", "c3"}) {
		t.Fatalf("ending %v", got)
	}

	// On the next connection the host asks the relay to let each go, and stops asking once it did.
	var sent []string
	b.host.connected(func(message []byte) {
		if message[0] == frameUnsubscribe {
			sent = append(sent, string(message[1:]))
		}
	})
	if !slices.Equal(sent, []string{"a1", "b2", "c3"}) {
		t.Fatalf("unsubscribed %v", sent)
	}
	for _, id := range sent {
		b.host.receive(append([]byte{frameSaved}, id...))
	}
	if got := s.unsubscribing(); len(got) != 0 {
		t.Fatalf("still ending %v", got)
	}
}

func TestAGoneSubscriptionIsNotPushedToAgain(t *testing.T) {
	b := newBench(t)
	s := b.host.store
	s.savePushTarget(pushTarget{Device: []byte("phone"), Subscription: "a1", StartsSubscription: "b2"})
	s.saveActivityTargets([]activityTarget{{Device: []byte("phone"), Subscription: "c3"}})
	b.host.receive(append([]byte{frameGone}, "a1"...))
	b.host.receive(append([]byte{frameGone}, "c3"...))
	targets := s.pushTargets()
	if len(targets) != 1 || targets[0].Subscription != "" || targets[0].StartsSubscription != "b2" {
		t.Fatalf("kept %+v", targets)
	}
	if len(s.activityTargets()) != 0 {
		t.Fatalf("kept %+v", s.activityTargets())
	}
}
