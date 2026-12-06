package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"
)

// A store is the folder this host keeps its key and its paired phones in. Only the user who runs the host can read it.
// `farol-host pair` and the running host are two processes, and this folder is how one tells the other of a code.
type store struct {
	dir string
}

// openStore uses FAROL_HOST_DIR when set, and the user's config folder otherwise.
func openStore() (store, error) {
	dir := os.Getenv("FAROL_HOST_DIR")
	if dir == "" {
		config, err := os.UserConfigDir()
		if err != nil {
			return store{}, err
		}
		dir = filepath.Join(config, "farol-host")
		// Before it was farol-host it was farol-remote. Its folder moves over, so the key and the paired phones stay.
		if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
			_ = os.Rename(filepath.Join(config, "farol-remote"), dir)
		}
	}
	return store{dir}, os.MkdirAll(dir, 0o700)
}

func (s store) write(name string, content []byte) error {
	// Written beside and moved into place, so the other process never reads half a file.
	beside := filepath.Join(s.dir, name+".new")
	if err := os.WriteFile(beside, content, 0o600); err != nil {
		return err
	}
	return os.Rename(beside, filepath.Join(s.dir, name))
}

// key is made the first time it is asked for, and the same from then on.
func (s store) key() (deviceKey, error) {
	text, err := os.ReadFile(filepath.Join(s.dir, "key"))
	if errors.Is(err, fs.ErrNotExist) {
		key, err := newDeviceKey()
		if err != nil {
			return deviceKey{}, err
		}
		return key, s.write("key", []byte(base64.StdEncoding.EncodeToString(key.stored())))
	}
	if err != nil {
		return deviceKey{}, err
	}
	stored, err := base64.StdEncoding.DecodeString(string(bytes.TrimSpace(text)))
	if err != nil {
		return deviceKey{}, err
	}
	return loadDeviceKey(stored)
}

func (s store) devices() []device {
	var devices []device
	if text, err := os.ReadFile(filepath.Join(s.dir, "devices.json")); err == nil {
		json.Unmarshal(text, &devices)
	}
	return devices
}

func (s store) saveDevices(devices []device) error {
	text, _ := json.MarshalIndent(devices, "", "  ")
	return s.write("devices.json", text)
}

// add remembers a phone. One that pairs again takes the place of its older self.
func (s store) add(paired device) error {
	return s.saveDevices(append(without(s.devices(), paired.Key), paired))
}

// forget stops letting a phone in, and stops notifying it and updating its Live Activity.
// Its subscriptions are ended at the relay the next time this host is connected.
func (s store) forget(key []byte) error {
	if err := s.saveDevices(without(s.devices(), key)); err != nil {
		return err
	}
	ending := s.unsubscribing()
	for _, t := range s.pushTargets() {
		if bytes.Equal(t.Device, key) {
			ending = append(ending, t.Subscription, t.StartsSubscription)
		}
	}
	for _, t := range s.activityTargets() {
		if bytes.Equal(t.Device, key) {
			ending = append(ending, t.Subscription)
		}
	}
	ending = slices.DeleteFunc(ending, func(id string) bool { return id == "" })
	if err := s.saveUnsubscribing(ending); err != nil {
		return err
	}
	pushes := slices.DeleteFunc(s.pushTargets(), func(t pushTarget) bool { return bytes.Equal(t.Device, key) })
	text, _ := json.MarshalIndent(pushes, "", "  ")
	if err := s.write("notify.json", text); err != nil {
		return err
	}
	s.saveActivityTargets(slices.DeleteFunc(s.activityTargets(), func(t activityTarget) bool { return bytes.Equal(t.Device, key) }))
	return nil
}

func without(devices []device, key []byte) []device {
	kept := []device{}
	for _, d := range devices {
		if !bytes.Equal(d.Key, key) {
			kept = append(kept, d)
		}
	}
	return kept
}

// newOffer makes a code that works once and lasts two minutes, and leaves it where the running host finds it.
func (s store) newOffer(relay string, host deviceKey, now time.Time) (offer, error) {
	secret := make([]byte, 32)
	rand.Read(secret)
	shown := offer{Relay: relay, Mac: host.public, Secret: secret, Expires: int64(now.Add(2*time.Minute).Sub(year2001) / time.Second)}
	text, _ := json.Marshal(shown)
	return shown, s.write("offer.json", text)
}

// offer is the code on screen, if one is.
func (s store) offer() (offer, bool) {
	var shown offer
	text, err := os.ReadFile(filepath.Join(s.dir, "offer.json"))
	if err != nil || json.Unmarshal(text, &shown) != nil {
		return offer{}, false
	}
	return shown, true
}

func (s store) spendOffer() {
	os.Remove(filepath.Join(s.dir, "offer.json"))
}

// Kept open for as long as the host runs, which is what holds the lock.
var lockFile *os.File

// lock is true for the one host that may run from this folder.
func (s store) lock() bool {
	file, err := os.OpenFile(filepath.Join(s.dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false
	}
	lockFile = file
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}

// unsubscribing is the subscriptions of forgotten phones that the relay has not yet let go.
func (s store) unsubscribing() []string {
	var ids []string
	if text, err := os.ReadFile(filepath.Join(s.dir, "unsubscribe.json")); err == nil {
		json.Unmarshal(text, &ids)
	}
	return ids
}

func (s store) saveUnsubscribing(ids []string) error {
	text, _ := json.Marshal(slices.Compact(slices.Sorted(slices.Values(ids))))
	return s.write("unsubscribe.json", text)
}

// subscriptionGone forgets a subscription the relay let go or no longer has, wherever this host kept it.
func (s store) subscriptionGone(id string) {
	if id == "" {
		return
	}
	if ids := s.unsubscribing(); slices.Contains(ids, id) {
		s.saveUnsubscribing(slices.DeleteFunc(ids, func(each string) bool { return each == id }))
	}
	pushes, changed := s.pushTargets(), false
	for i := range pushes {
		if pushes[i].Subscription == id {
			pushes[i].Subscription, changed = "", true
		}
		if pushes[i].StartsSubscription == id {
			pushes[i].StartsSubscription, changed = "", true
		}
	}
	if changed {
		text, _ := json.MarshalIndent(pushes, "", "  ")
		s.write("notify.json", text)
	}
	activities := s.activityTargets()
	if kept := slices.DeleteFunc(slices.Clone(activities), func(t activityTarget) bool { return t.Subscription == id }); len(kept) != len(activities) {
		s.saveActivityTargets(kept)
	}
}
