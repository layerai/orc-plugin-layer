package publishing

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/layerai/layer-go/api"
)

const metaConfig = `{
	"meta.*": {"account": {"ad_account_id": "act_1", "ad_set_id": "2"}, "options": {"page_id": "3"}, "link": "https://example.com/game"},
	"meta.reels": {"account": {"ad_account_id": "act_1", "ad_set_id": "9"}}
}`

func TestConfigPicksTheMostSpecificDestination(t *testing.T) {
	c, err := ParseConfig(metaConfig)
	if err != nil {
		t.Fatal(err)
	}

	reels, err := c.For("meta.reels")
	if err != nil || reels.Account["ad_set_id"] != "9" {
		t.Errorf("meta.reels = %+v, %v; want its own ad set", reels, err)
	}

	feed, err := c.For("meta.feed")
	if err != nil || feed.Account["ad_set_id"] != "2" || feed.Options["page_id"] != "3" {
		t.Errorf("meta.feed = %+v, %v; want meta.*", feed, err)
	}

	if _, err := c.For("tiktok.in_feed"); err == nil || !strings.Contains(err.Error(), `"tiktok.*"`) {
		t.Errorf("a target with no destination: %v", err)
	}
}

func TestConfigRefusesWhatItCannotUse(t *testing.T) {
	for name, raw := range map[string]string{
		"not a map":     `["meta.*"]`,
		"no account":    `{"meta.*": {"link": "https://example.com"}}`,
		"bad pattern":   `{"meta.re*": {"account": {"ad_set_id": "1"}}}`,
		"no network":    `{"reels": {"account": {"ad_set_id": "1"}}}`,
		"unknown field": `{"meta.*": {"account": {"ad_set_id": "1"}, "ad_set": "1"}}`,
	} {
		if _, err := ParseConfig(raw); err == nil {
			t.Errorf("%s: accepted %s", name, raw)
		}
	}

	if c, err := ParseConfig(""); err != nil || len(c) != 0 {
		t.Errorf("no config: %v, %v", c, err)
	}
}

func request() Request {
	return Request{
		Deliverable: "deliverable.ua_video[meta.reels,en,reward]",
		Hash:        "sha256:aa",
		Creative:    "ff_ua_video_meta_en_reward_v2",
		Target:      Target{ID: "meta.reels", Network: "meta"},
		Files:       []File{{Ref: "sha256:bb", MediaType: "video/mp4"}},
		Text:        map[string]string{"primary_text": "Save the festival", "headline": "Play now", "cta": "install"},
	}
}

func TestBodyIsAPausedMetaAdUnderTheCreativeName(t *testing.T) {
	c, _ := ParseConfig(metaConfig)
	d, _ := c.For("meta.feed")
	file := uuid.New()

	body, skipped, err := Body(request(), d, []uuid.UUID{file})
	if err != nil {
		t.Fatal(err)
	}

	got, _ := json.Marshal(body)
	var m map[string]any
	_ = json.Unmarshal(got, &m)

	want := map[string]any{
		"channel":       "meta_ads",
		"placement_key": "meta_ads:generic",
		"name":          "ff_ua_video_meta_en_reward_v2",
		"is_published":  false,
		"link":          "https://example.com/game",
	}
	for k, v := range want {
		if m[k] != v {
			t.Errorf("%s = %v, want %v", k, m[k], v)
		}
	}
	if ids := m["file_ids"].([]any); len(ids) != 1 || ids[0] != file.String() {
		t.Errorf("file_ids = %v", ids)
	}
	if account := m["account"].(map[string]any); account["ad_set_id"] != "2" {
		t.Errorf("account = %v", account)
	}
	if copyTexts := m["copy_texts"].(map[string]any); copyTexts["primary_text"] != "Save the festival" || copyTexts["title"] != "Play now" {
		t.Errorf("copy_texts = %v", copyTexts)
	}
	if len(skipped) != 1 || skipped[0] != "cta" {
		t.Errorf("skipped = %v, want the field Meta has no place for", skipped)
	}
	if _, ok := m["replaces_id"]; ok {
		t.Error("a first version names a version it replaces")
	}
}

func TestBodyReplacesThePreviousVersion(t *testing.T) {
	previous := uuid.New()
	r := request()
	r.Previous = &Published{ExternalID: previous.String()}

	body, _, err := Body(r, Destination{Account: map[string]any{"ad_set_id": "2"}}, []uuid.UUID{uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := body.ReplacesId.Get(); got != previous {
		t.Errorf("replaces_id = %v, want %v", got, previous)
	}

	r.Previous = &Published{ExternalID: "120210000000001"}
	if _, _, err := Body(r, Destination{Account: map[string]any{"ad_set_id": "2"}}, []uuid.UUID{uuid.New()}); err == nil {
		t.Error("a previous ID that is not a channel export was accepted")
	}
}

func TestCheck(t *testing.T) {
	if err := request().Check(); err != nil {
		t.Errorf("a Meta request: %v", err)
	}

	r := request()
	r.Target = Target{ID: "tiktok.in_feed", Network: "tiktok"}
	if err := r.Check(); err == nil || !strings.Contains(err.Error(), "meta.*") {
		t.Errorf("a TikTok target: %v", err)
	}

	r = request()
	r.Files = nil
	if err := r.Check(); err == nil {
		t.Error("a request with no files was accepted")
	}

	// A target that names no network is read from its ID.
	r = request()
	r.Target = Target{ID: "meta.feed"}
	if r.Network() != "meta" {
		t.Errorf("Network() = %q", r.Network())
	}
}

func TestIdempotencyKeysNameOneVersion(t *testing.T) {
	a := request()
	b := request()
	b.Hash = "sha256:cc"

	if IdempotencyKey(a) != IdempotencyKey(request()) {
		t.Error("the same version gets different keys")
	}
	if IdempotencyKey(a) == IdempotencyKey(b) {
		t.Error("two versions share a key")
	}
	if RetireKey("x") == RetireKey("y") {
		t.Error("two exports share a retire key")
	}
}

func TestStatus(t *testing.T) {
	id := uuid.New()
	out := func(status api.PublishStatus) api.ChannelExportOutput {
		return api.ChannelExportOutput{ChannelExportId: id, Status: status}
	}

	if o := Status(out(api.PublishStatusPending)); o.Done || o.Err != nil {
		t.Errorf("pending = %+v", o)
	}

	published := out(api.PublishStatusPublished)
	published.Url = nullable.NewNullableWithValue("https://adsmanager.facebook.com/x")
	published.Name = nullable.NewNullableWithValue("ff_poster_en_v1 [E-1a2b3c4d]")
	if o := Status(published); !o.Done || o.ExternalID != id.String() || o.URL == "" || o.Name != "ff_poster_en_v1 [E-1a2b3c4d]" {
		t.Errorf("published = %+v", o)
	}

	failed := out(api.PublishStatusFailed)
	failed.Error = nullable.NewNullableWithValue("The ad set is archived.")
	if o := Status(failed); o.Err == nil || !strings.Contains(o.Err.Error(), "The ad set is archived.") {
		t.Errorf("failed = %+v", o)
	}

	for _, s := range []api.PublishStatus{api.PublishStatusRetiring, api.PublishStatusRetired, "lost"} {
		if o := Status(out(s)); o.Err == nil {
			t.Errorf("%s = %+v, want an error", s, o)
		}
	}
}
