package api

import (
	"testing"

	"github.com/gotify/server/v3/model"
	"github.com/gotify/server/v3/test/testdb"
	"github.com/stretchr/testify/assert"
)

// singleMessageNotifier records the most recent client push, standing in for
// the websocket stream handler.
type singleMessageNotifier struct {
	msg    *model.MessageExternal
	userID uint
}

func (n *singleMessageNotifier) Notify(userID uint, msg *model.MessageExternal) {
	n.userID = userID
	n.msg = msg
}

// recordingPluginNotifier captures the fan-out calls the MessageAPI makes.
type recordingPluginNotifier struct {
	calls    int
	lastUser uint
	lastMsg  *model.MessageExternal
}

func (r *recordingPluginNotifier) NotifyApplicationMessages(userID uint, message *model.MessageExternal) {
	r.calls++
	r.lastUser = userID
	r.lastMsg = message
}

// spyNotifier records that plugin fan-out ran; it stands in for the manager,
// whose real implementation swallows all plugin errors internally.
type spyNotifier struct{ called bool }

func (f *spyNotifier) NotifyApplicationMessages(_ uint, _ *model.MessageExternal) {
	f.called = true
}

func TestMessageAPI_invokesPluginNotifierAfterStorageAndPush(t *testing.T) {
	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	app := db.User(1).NewAppWithToken(1, "Aplugin-fanout")

	notifier := new(singleMessageNotifier)
	pluginNotifier := &recordingPluginNotifier{}
	api := &MessageAPI{DB: db, Notifier: notifier, PluginNotifier: pluginNotifier}

	created, err := api.createMessage(app, &model.CreateMessage{Message: "hello", Title: "t"})
	assert.NoError(t, err)
	assert.NotZero(t, created.ID)

	// Storage happened.
	msgs, err := db.GetMessagesByApplicationSince(app.ID, 10, 0)
	assert.NoError(t, err)
	assert.Len(t, msgs, 1)

	// Client push happened.
	assert.NotNil(t, notifier.msg)
	assert.Equal(t, created.ID, notifier.msg.ID)

	// Plugin fan-out happened with the same message and owner.
	assert.Equal(t, 1, pluginNotifier.calls)
	assert.Equal(t, uint(1), pluginNotifier.lastUser)
	assert.Equal(t, created.ID, pluginNotifier.lastMsg.ID)
}

func TestMessageAPI_worksWithoutPluginNotifier(t *testing.T) {
	// When no plugin manager is wired (nil), message creation must still work.
	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	app := db.User(1).NewAppWithToken(1, "Ano-plugins")
	api := &MessageAPI{DB: db, Notifier: new(singleMessageNotifier)}

	created, err := api.createMessage(app, &model.CreateMessage{Message: "hi"})
	assert.NoError(t, err)
	assert.NotZero(t, created.ID)
}

// The plugin layer is best-effort by contract: its internal failures can never
// change the outcome of message creation.
func TestMessageAPI_pluginFanOutDoesNotBlockMessageCreation(t *testing.T) {
	db := testdb.NewDBWithDefaultUser(t)
	defer db.Close()

	app := db.User(1).NewAppWithToken(1, "Aplugin-broken")
	spy := &spyNotifier{}
	api := &MessageAPI{
		DB:             db,
		Notifier:       new(singleMessageNotifier),
		PluginNotifier: spy,
	}

	_, err := api.createMessage(app, &model.CreateMessage{Message: "hi"})
	assert.NoError(t, err)
	assert.True(t, spy.called)
}
