package telegram

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/message"
	"github.com/gotd/td/telegram/message/styling"
	"github.com/gotd/td/tg"
	"github.com/gotd/td/tgerr"
)

func (u *Uploader) sendMTProtoHeader(
	ctx context.Context,
	photos []headerPhoto,
	caption string,
) ([]sentHeaderPhoto, error) {
	media := make([]message.MultiMediaOption, 0, len(photos))
	for i, photo := range photos {
		var text []message.StyledTextOption
		if i == 0 {
			text = []message.StyledTextOption{styling.Plain(caption)}
		}
		if photo.cached != "" {
			var input tg.InputPhoto
			if err := json.Unmarshal([]byte(photo.cached), &input); err != nil {
				return nil, &invalidHeaderPhotoError{cause: fmt.Errorf("decode cached photo: %w", err)}
			}
			media = append(media, message.Photo(&input, text...))

			continue
		}
		file, err := u.newUploader().FromBytes(ctx, photo.filename, photo.data)
		if err != nil {
			return nil, fmt.Errorf("upload header photo: %w", err)
		}
		media = append(media, message.UploadedPhoto(file, text...))
	}

	builder := message.NewSender(u.client).To(u.peer.InputPeerClass).Background().Silent()
	updates, err := builder.Album(ctx, media[0], media[1:]...)
	if err != nil {
		if IsFileReferenceError(err) || tgerr.Is(err, "PHOTO_INVALID", "MEDIA_EMPTY") {
			return nil, &invalidHeaderPhotoError{cause: err}
		}

		return nil, fmt.Errorf("send header photo album: %w", err)
	}

	return mtprotoHeaderPhotos(updates)
}

func mtprotoHeaderPhotos(updates tg.UpdatesClass) ([]sentHeaderPhoto, error) {
	if short, ok := updates.(*tg.UpdateShortSentMessage); ok {
		return []sentHeaderPhoto{mtprotoHeaderPhoto(short.ID, short.Media)}, nil
	}
	list, err := updateList(updates)
	if err != nil {
		return nil, err
	}
	var sent []sentHeaderPhoto
	for _, update := range list {
		msg, ok, err := messageFromUpdate(update)
		if err != nil || !ok {
			continue
		}
		if _, ok := msg.Media.(*tg.MessageMediaPhoto); ok {
			sent = append(sent, mtprotoHeaderPhoto(msg.ID, msg.Media))
		}
	}
	if len(sent) == 0 {
		return nil, errors.New("telegram updates contain no header photos")
	}
	// IDs within a single media group follow its submitted order.
	slices.SortFunc(sent, func(a, b sentHeaderPhoto) int {
		return a.messageID - b.messageID
	})

	return sent, nil
}

func mtprotoHeaderPhoto(id int, media tg.MessageMediaClass) sentHeaderPhoto {
	result := sentHeaderPhoto{messageID: id, cacheValue: ""}
	picture, ok := media.(*tg.MessageMediaPhoto)
	if !ok {
		return result
	}
	photo, ok := picture.Photo.(*tg.Photo)
	if !ok || len(photo.FileReference) == 0 {
		return result
	}
	value, err := json.Marshal(tg.InputPhoto{
		ID: photo.ID, AccessHash: photo.AccessHash, FileReference: photo.FileReference,
	})
	if err == nil {
		result.cacheValue = string(value)
	}

	return result
}

func (u *Uploader) audioSender(ctx context.Context, peer InputPeer) *message.Builder {
	reply, _ := ctx.Value(headerReplyKey{}).(downloadHeaderReply)
	client := u.client
	if reply.messageID != 0 {
		// gotd's builder accepts a reply ID. Extend it with the topic root
		// and recover from a definite rejection if the header was deleted.
		client = tg.NewClient(telegram.InvokeFunc(func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			switch req := input.(type) {
			case *tg.MessagesSendMediaRequest:
				return sendAudioReply(ctx, u.client.Invoker(), req, output, reply)
			case *tg.MessagesSendMultiMediaRequest:
				return sendAudioReply(ctx, u.client.Invoker(), req, output, reply)
			default:
				return u.client.Invoker().Invoke(ctx, input, output)
			}
		}))
	}
	builder := message.NewSender(client).To(peer.InputPeerClass).Clear().Background().Silent()
	if reply.messageID != 0 {
		builder.Reply(reply.messageID)
	}

	return builder
}

// audioReplyRequest is the reply field shared by gotd's single and grouped media RPCs.
type audioReplyRequest interface {
	bin.Encoder
	GetReplyTo() (tg.InputReplyToClass, bool)
	SetReplyTo(reply tg.InputReplyToClass)
}

func sendAudioReply(
	ctx context.Context,
	invoker tg.Invoker,
	request audioReplyRequest,
	output bin.Decoder,
	reply downloadHeaderReply,
) error {
	target, _ := request.GetReplyTo()
	if ref, ok := target.(*tg.InputReplyToMessage); ok && reply.threadID > 1 && reply.threadID != reply.messageID {
		ref.SetTopMsgID(reply.threadID)
	}
	err := invoker.Invoke(ctx, request, output)
	if err == nil {
		return nil
	}
	if !tgerr.Is(err, "REPLY_MESSAGE_ID_INVALID") || ctx.Err() != nil {
		return fmt.Errorf("send audio reply: %w", err)
	}
	if reply.threadID > 1 {
		request.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: reply.threadID}) //nolint:exhaustruct_v5
	} else {
		switch req := request.(type) {
		case *tg.MessagesSendMediaRequest:
			req.ReplyTo = nil
			req.Flags.Unset(0)
		case *tg.MessagesSendMultiMediaRequest:
			req.ReplyTo = nil
			req.Flags.Unset(0)
		}
	}

	if err := invoker.Invoke(ctx, request, output); err != nil {
		return fmt.Errorf("send audio after header reply rejection: %w", err)
	}

	return nil
}
