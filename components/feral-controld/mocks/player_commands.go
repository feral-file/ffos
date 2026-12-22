package mocks

import (
	"context"
	"fmt"

	"github.com/feral-file/ffos-user/components/feral-controld/commands"
)

// CommandSender is the playercontrol.Sender the router, refresher, scheduler
// and device-control tests drive. It hands Player each command as the JSON
// controld built for it (commands.Command.JSON), before playercontrol.Native
// translates it into playerlink operations, so a test asserts on what
// controld asked of the player. Production packages must not import mocks;
// the native translation is tested in playercontrol.
type CommandSender struct{ Player Player }

// Player receives one call per command sent to the player. MockPlayer
// (player.go) and the hand-written test fakes satisfy it.
type Player interface {
	Ready() bool
	Send(payload string) (interface{}, error)
}

func (s CommandSender) Ready(context.Context) bool { return s.Player != nil && s.Player.Ready() }
func (s CommandSender) Send(_ context.Context, command commands.Command) (interface{}, error) {
	if s.Player == nil {
		return nil, fmt.Errorf("player unavailable")
	}
	data, err := command.JSON()
	if err != nil {
		return nil, err
	}
	return s.Player.Send(string(data))
}
