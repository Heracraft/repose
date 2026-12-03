package api

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/google/uuid"
)

// FakeVAPIDPublicKey is the key the fake gives browsers to subscribe
// with (I-1926). Its private half is nowhere: the fake sends no push.
const FakeVAPIDPublicKey = "BP7tlV4m5dCpXvm8dFyjI6orQ-nWt7g0R6Uj3aD8QYY9zluKcH8QGBA6J3slemtd4XYMaSY2ynjb-SOylcRf-Rc"

type pushDevice struct {
	ID           string    `json:"id"`
	Label        string    `json:"label"`
	CreatedAt    time.Time `json:"created_at"`
	EndpointHash string    `json:"endpoint_hash"`
}

type pushView struct {
	PublicKey string       `json:"public_key"`
	Devices   []pushDevice `json:"devices"`
}

func pushOf(u *userRec) *pushView {
	v := &pushView{PublicKey: FakeVAPIDPublicKey, Devices: []pushDevice{}}
	for i := len(u.PushDevices) - 1; i >= 0; i-- {
		v.Devices = append(v.Devices, u.PushDevices[i])
	}
	return v
}

func pushHash(endpoint string) string {
	sum := sha256.Sum256([]byte(endpoint))
	return hex.EncodeToString(sum[:8])
}

// addPushSubscription is POST /me/push-subscriptions, as the api answers
// it: the same endpoint again replaces its row.
func (f *Fake) addPushSubscription(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	var body struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
	}
	if e := decodeBody(r, &body, false); e != nil {
		return e
	}
	if body.Endpoint == "" || body.Keys.P256dh == "" || body.Keys.Auth == "" {
		return invalid("endpoint, keys.p256dh and keys.auth are required")
	}
	h := pushHash(body.Endpoint)
	kept := u.PushDevices[:0]
	for _, d := range u.PushDevices {
		if d.EndpointHash != h {
			kept = append(kept, d)
		}
	}
	d := pushDevice{ID: uuid.NewString(), Label: "Chrome on Linux", CreatedAt: f.now().UTC(), EndpointHash: h}
	u.PushDevices = append(kept, d)
	writeJSON(w, http.StatusCreated, d)
	return nil
}

func (f *Fake) deletePushSubscription(w http.ResponseWriter, r *http.Request) *apiError {
	u := userFrom(r)
	id := r.PathValue("id")
	for i, d := range u.PushDevices {
		if d.ID == id {
			u.PushDevices = append(u.PushDevices[:i], u.PushDevices[i+1:]...)
			w.WriteHeader(http.StatusNoContent)
			return nil
		}
	}
	return notFound("browser")
}
