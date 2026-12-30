package channelroute_test

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelimages"
	"github.com/nwverse/persona/server/internal/assistant/channelimages/channelfiles"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/remoteimage"
)

func pictureFetcher(fetched *[]string) func(context.Context, string, string, int) (*remoteimage.Image, error) {
	return func(_ context.Context, caller, address string, size int) (*remoteimage.Image, error) {
		*fetched = append(*fetched, fmt.Sprintf("%s %s %d", caller, address, size))
		switch {
		case strings.Contains(address, "/missing"):
			return nil, &remoteimage.Error{Code: remoteimage.CodeFetchFailed, Status: 502, Detail: "gone"}
		case strings.Contains(address, "/heic"):
			return &remoteimage.Image{Type: "image/heic", Data: []byte("heic")}, nil
		case strings.Contains(address, "/big") && size >= 2048:
			return &remoteimage.Image{Type: "image/jpeg", Data: bytes.Repeat([]byte{1}, channel.ImageMost+1)}, nil
		}
		return &remoteimage.Image{Type: "image/jpeg", Data: []byte("jpeg:" + address + fmt.Sprint(size))}, nil
	}
}

func sendPictures(t *testing.T, text, kind string, imagesOut, fetchImages bool) ([]map[string]any, []string) {
	t.Helper()
	var sends []map[string]any
	var fetched []string
	collect := func(text string) (string, []channel.Blob, []channel.Blob) {
		if !imagesOut {
			return text, nil, nil
		}
		get := pictureFetcher(&fetched)
		if !fetchImages {
			get = nil
		}
		clean, images := channelimages.Collect(t.Context(), "examplechat", text, "zh-Hans", channelimages.Root{}, nil, get, t.Logf)
		return clean, images, nil
	}
	view := channel.View{ID: "examplechat", Capabilities: channel.Capabilities{MaxText: 3500, ImagesOut: imagesOut}}
	reply := channel.SendParams{Text: text, Kind: kind, ReplyTo: "m1", Ref: "run-1"}
	if err := channelroute.SendPieces(view, reply, proto.ToneCardRef{}, collect, func(params map[string]any) error {
		sends = append(sends, params)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return sends, fetched
}

func TestChannelAnswerSendsItsPictures(t *testing.T) {
	answer := strings.Join([]string{
		"结论：图在下面。",
		"",
		"![图表](https://pics.example/chart.png)",
		"",
		"![坏的](https://pics.example/missing.png) ![苹果格式](https://pics.example/heic.heic)",
		"",
		"```md",
		"![代码里的](https://pics.example/code.png)",
		"```",
		"行内 ![内联](https://pics.example/inline.png) 留着",
	}, "\n")
	got, fetched := sendPictures(t, answer, channel.OutAnswer, true, true)
	if len(got) != 1 {
		t.Fatalf("sent %d messages", len(got))
	}
	pics, _ := got[0]["images"].([]channel.Blob)
	if len(pics) != 1 || pics[0].MIME != "image/jpeg" || string(pics[0].Data) != "jpeg:https://pics.example/chart.png2048" {
		t.Fatalf("sent pictures %+v", pics)
	}
	text := got[0]["text"].(string)
	for _, want := range []string{
		"结论：图在下面。",
		i18n.T("zh-Hans", "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("坏的"), "url": i18n.Verbatim("https://pics.example/missing.png")}),
		i18n.T("zh-Hans", "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("苹果格式"), "url": i18n.Verbatim("https://pics.example/heic.heic")}),
		"![代码里的](https://pics.example/code.png)",
		"行内 ![内联](https://pics.example/inline.png) 留着",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("text lost %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "chart.png") || strings.Contains(text, "\n\n\n") {
		t.Errorf("text:\n%s", text)
	}
	for _, fetch := range fetched {
		if strings.Contains(fetch, "code.png") || strings.Contains(fetch, "inline.png") || !strings.HasPrefix(fetch, "channel:examplechat ") {
			t.Errorf("fetched %q", fetch)
		}
	}
}

func TestChannelAnswerKeepsPicturesAsTextWithoutImagesOut(t *testing.T) {
	answer := "看图\n\n![图表](https://pics.example/chart.png)\n\n![本机](/Users/me/.persona/assistant/chart.png)"
	for _, tc := range []struct {
		imagesOut bool
		kind      string
	}{
		{false, channel.OutAnswer},
		{true, channel.OutNote},
	} {
		got, fetched := sendPictures(t, answer, tc.kind, tc.imagesOut, true)
		if len(got) != 1 || got[0]["text"] != answer || got[0]["images"] != nil || len(fetched) != 0 {
			t.Fatalf("sent %v, fetched %v", got, fetched)
		}
	}
}

func TestChannelAnswerPictureLimits(t *testing.T) {
	lines := []string{"![大图](https://pics.example/big.jpg)"}
	for index := range channel.ImagesMost {
		lines = append(lines, fmt.Sprintf("![第%d张](https://pics.example/%d.png)", index, index))
	}
	got, fetched := sendPictures(t, strings.Join(lines, "\n"), channel.OutPush, true, true)
	if len(got) != 1 {
		t.Fatalf("sent %d messages", len(got))
	}
	pics, _ := got[0]["images"].([]channel.Blob)
	if len(pics) != channel.ImagesMost || string(pics[0].Data) != "jpeg:https://pics.example/big.jpg1024" {
		t.Fatalf("sent %d pictures with unexpected first image", len(pics))
	}
	last := fmt.Sprintf("https://pics.example/%d.png", channel.ImagesMost-1)
	if text := got[0]["text"].(string); !strings.Contains(text, last) || strings.Contains(text, "big.jpg") {
		t.Fatalf("text %q", text)
	}
	if len(fetched) != channel.ImagesMost+1 {
		t.Fatalf("fetched %v", fetched)
	}
	got, _ = sendPictures(t, "![只有图](https://pics.example/only.png)", channel.OutAnswer, true, true)
	if len(got) != 1 || got[0]["text"] != "" || len(got[0]["images"].([]channel.Blob)) != 1 {
		t.Fatalf("sent %v", got)
	}
}

func TestChannelAnswerNamesEveryPictureWhenNoneIsSent(t *testing.T) {
	answer := "看图\n\n![坏的](https://pics.example/missing.png)\n\n完"
	link := i18n.T("zh-Hans", "assistant-channels_plugin.image_link", i18n.Args{"alt": i18n.Verbatim("坏的"), "url": i18n.Verbatim("https://pics.example/missing.png")})
	for _, fetchImages := range []bool{true, false} {
		got, _ := sendPictures(t, answer, channel.OutAnswer, true, fetchImages)
		if len(got) != 1 || got[0]["images"] != nil || got[0]["text"] != "看图\n\n"+link+"\n\n完" {
			t.Fatalf("sent %v with fetcher available=%t", got, fetchImages)
		}
	}
}

func TestChannelAnswerSendsEachFileInItsOwnFrame(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".persona", "assistant")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	mp3Path := filepath.Join(dir, "track 1.mp3")
	pdfPath := filepath.Join(dir, "summary.pdf")
	if err := os.WriteFile(mp3Path, []byte("ID3mp3"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pdfPath, []byte("%PDF-1.7"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := channelfiles.NewRoot(dir, home)

	t.Run("text plus images plus two files split into per-file frames", func(t *testing.T) {
		var sends []map[string]any
		var fetched []string
		view := channel.View{ID: "wechat", Kind: channel.KindIM, Capabilities: channel.Capabilities{MaxText: 3500, ImagesOut: true, FilesOut: true}}
		reply := channel.SendParams{
			Ref:     "run-42",
			Kind:    channel.OutAnswer,
			ReplyTo: "m1",
			Text: strings.Join([]string{
				"Here are the results.",
				"",
				"![chart](https://pics.example/chart.png)",
				"",
				"[Track 1](<" + mp3Path + ">)",
				"",
				"[Summary](" + pdfPath + ")",
			}, "\n"),
		}
		collect := func(text string) (string, []channel.Blob, []channel.Blob) {
			clean, images := channelimages.Collect(t.Context(), "wechat", text, "en", channelimages.Root{}, nil, pictureFetcher(&fetched), t.Logf)
			clean, files := channelfiles.Collect("wechat", clean, "en", view.Capabilities.FilesOut, root, "Studio Mac", t.Logf)
			return clean, images, files
		}
		if err := channelroute.SendPieces(view, reply, proto.ToneCardRef{}, collect, func(params map[string]any) error {
			sends = append(sends, params)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(sends) != 3 {
			t.Fatalf("got %d frames, want 3 (1 text+image + 2 file frames): %+v", len(sends), sends)
		}
		if sends[0]["ref"] != "run-42" || sends[0]["text"] != "Here are the results." || sends[0]["files"] != nil {
			t.Fatalf("unexpected first frame: %+v", sends[0])
		}
		if imgs, _ := sends[0]["images"].([]channel.Blob); len(imgs) != 1 {
			t.Fatalf("expected 1 image on first frame, got %+v", imgs)
		}
		for i, wantName := range []string{"track 1.mp3", "summary.pdf"} {
			frame := sends[i+1]
			wantRef := fmt.Sprintf("run-42#file-%d", i+1)
			if frame["ref"] != wantRef || frame["text"] != "" || frame["images"] != nil {
				t.Fatalf("file frame %d mismatch: %+v", i+1, frame)
			}
			gotFiles, _ := frame["files"].([]channel.Blob)
			if len(gotFiles) != 1 || gotFiles[0].Name != wantName {
				t.Fatalf("file frame %d files=%+v, want %q", i+1, gotFiles, wantName)
			}
		}
	})

	t.Run("files only skips empty text frame and keeps stable refs", func(t *testing.T) {
		var sends []map[string]any
		view := channel.View{ID: "wechat", Kind: channel.KindIM, Capabilities: channel.Capabilities{MaxText: 3500, FilesOut: true}}
		reply := channel.SendParams{
			Ref:     "run-99",
			Kind:    channel.OutAnswer,
			ReplyTo: "m2",
			Text:    "[Track 1](<" + mp3Path + ">)",
		}
		collect := func(text string) (string, []channel.Blob, []channel.Blob) {
			clean, files := channelfiles.Collect("wechat", text, "en", true, root, "Studio Mac", t.Logf)
			return clean, nil, files
		}
		if err := channelroute.SendPieces(view, reply, proto.ToneCardRef{}, collect, func(params map[string]any) error {
			sends = append(sends, params)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if len(sends) != 1 {
			t.Fatalf("got %d frames, want 1: %+v", len(sends), sends)
		}
		if sends[0]["ref"] != "run-99#file-1" || sends[0]["text"] != "" {
			t.Fatalf("unexpected file-only frame: %+v", sends[0])
		}
		if gotFiles, _ := sends[0]["files"].([]channel.Blob); len(gotFiles) != 1 || gotFiles[0].MIME != "audio/mpeg" {
			t.Fatalf("unexpected files payload: %+v", gotFiles)
		}
	})

	t.Run("push and mention never attach files", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			viewKind channel.Kind
			kind     string
		}{
			{"push", channel.KindIM, channel.OutPush},
			{"mention", channel.KindMention, channel.OutAnswer},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var sends []map[string]any
				view := channel.View{ID: "wechat", Kind: tc.viewKind, Capabilities: channel.Capabilities{MaxText: 3500, FilesOut: true}}
				reply := channel.SendParams{Ref: "run-block", Kind: tc.kind, Text: "Hello"}
				collect := func(text string) (string, []channel.Blob, []channel.Blob) {
					return text, nil, []channel.Blob{{Name: "track 1.mp3", MIME: "audio/mpeg", Data: []byte("ID3")}}
				}
				if err := channelroute.SendPieces(view, reply, proto.ToneCardRef{}, collect, func(params map[string]any) error {
					sends = append(sends, params)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if len(sends) != 1 || sends[0]["files"] != nil {
					t.Fatalf("unexpected file dispatch on %s: %+v", tc.name, sends)
				}
			})
		}
	})
}
