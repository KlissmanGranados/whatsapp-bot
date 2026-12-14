package whatsapp

import (
	"context"
	"errors"
	"testing"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"google.golang.org/protobuf/proto"
)

func TestResolvePhone(t *testing.T) {
	pn := types.NewJID("584121234567", types.DefaultUserServer)
	knownLID := types.NewJID("111111111111111", types.HiddenUserServer)
	unknownLID := types.NewJID("999999999999999", types.HiddenUserServer)

	lookup := func(_ context.Context, lid types.JID) (types.JID, error) {
		if lid == knownLID {
			return pn, nil
		}
		return types.JID{}, errors.New("not found")
	}

	tests := []struct {
		name string
		src  types.MessageSource
		want string
	}{
		{
			name: "phone number sender",
			src:  types.MessageSource{Sender: pn},
			want: "584121234567",
		},
		{
			name: "phone number sender on a specific device",
			src:  types.MessageSource{Sender: types.JID{User: "584121234567", Server: types.DefaultUserServer, Device: 3}},
			want: "584121234567",
		},
		{
			name: "LID sender with phone number as alternative address",
			src:  types.MessageSource{Sender: unknownLID, SenderAlt: pn},
			want: "584121234567",
		},
		{
			name: "LID sender resolved through the LID store",
			src:  types.MessageSource{Sender: types.JID{User: knownLID.User, Server: types.HiddenUserServer, Device: 2}},
			want: "584121234567",
		},
		{
			name: "unresolvable LID sender yields no phone",
			src:  types.MessageSource{Sender: unknownLID},
			want: "",
		},
		{
			name: "group or other servers yield no phone",
			src:  types.MessageSource{Sender: types.NewJID("123-456", types.GroupServer)},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := resolvePhone(context.Background(), tt.src, lookup); got != tt.want {
				t.Fatalf("resolvePhone() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMessageText(t *testing.T) {
	tests := []struct {
		name string
		msg  *waE2E.Message
		want string
	}{
		{name: "plain text", msg: &waE2E.Message{Conversation: proto.String(" /verificar x ")}, want: "/verificar x"},
		{name: "extended text", msg: &waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("/revokar y")}}, want: "/revokar y"},
		{name: "image caption is not a command", msg: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("/verificar x")}}, want: ""},
		{name: "nil message", msg: nil, want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := messageText(tt.msg); got != tt.want {
				t.Fatalf("messageText() = %q, want %q", got, tt.want)
			}
		})
	}
}
