package admintest

import (
	"github.com/OneBusAway/vehicle-positions/internal/model"
	"github.com/OneBusAway/vehicle-positions/internal/store"
)

// NotedSignIns is a FailedSignInNoter that keeps what it was told.
type NotedSignIns struct{ Noted []store.FailedSignIn }

func (n *NotedSignIns) NoteFailedSignIn(user *model.User, ip, via string) {
	n.Noted = append(n.Noted, store.FailedSignIn{UserID: user.ID, IP: ip, Via: via})
}
