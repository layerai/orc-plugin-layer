package publishing

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
)

const googleConfig = `{
  "google_ads.*": {
    "account": {"customer_id": "3330000000", "campaign_id": "72", "ad_group_id": "95"},
    "options": {"demand_gen_ad": {"business_name": "Cozy Games", "headlines": ["Cozy up"], "descriptions": ["Play free today."]}},
    "link": "https://example.com/game",
    "logos": ["7f9c2ba4-e88f-4b6a-a1b3-6f1d2c3e4a5b"]
  }
}`

func googleRequest(ratios []string, files ...File) Request {
	return Request{
		Deliverable: "ff_ua_banner",
		Hash:        "h1",
		Creative:    "ff_ua_banner_google_en_v1",
		Target:      Target{ID: "google_ads.demand_gen_landscape", Network: "google_ads", AspectRatios: ratios},
		Files:       files,
		Text:        map[string]string{"headline": "Save the festival", "description": "Build your town.", "cta": "Play"},
	}
}

func googleBody(t *testing.T, r Request) (map[string]any, []string, error) {
	t.Helper()

	c, err := ParseConfig(googleConfig)
	if err != nil {
		t.Fatal(err)
	}
	d, _ := c.For(r.Target.ID)
	ids := make([]uuid.UUID, len(r.Files))
	for i := range ids {
		ids[i] = uuid.New()
	}

	body, skipped, err := Body(r, d, ids)
	if err != nil {
		return nil, nil, err
	}
	raw, _ := json.Marshal(body)
	var m map[string]any
	_ = json.Unmarshal(raw, &m)

	return m, skipped, nil
}

func TestAGoogleImageIsAPausedDemandGenAdWithItsSlotAndTheLogos(t *testing.T) {
	m, skipped, err := googleBody(t, googleRequest([]string{"1.91:1"}, File{Ref: "a", MediaType: "image/png"}))
	if err != nil {
		t.Fatal(err)
	}

	if m["channel"] != "google_ads" || m["placement_key"] != demandGenImage || m["is_published"] != false {
		t.Errorf("body = %v, want a paused Demand Gen image ad", m)
	}
	ids := m["file_ids"].([]any)
	if len(ids) != 2 || ids[1] != "7f9c2ba4-e88f-4b6a-a1b3-6f1d2c3e4a5b" {
		t.Errorf("file_ids = %v, want the image then the logo", ids)
	}

	options := m["options"].(map[string]any)
	if roles := options["asset_roles"]; !reflect.DeepEqual(roles, []any{"MARKETING_IMAGE", "LOGO"}) {
		t.Errorf("asset_roles = %v", roles)
	}
	ad := options["demand_gen_ad"].(map[string]any)
	want := map[string]any{
		"name":          "ff_ua_banner_google_en_v1",
		"final_url":     "https://example.com/game",
		"business_name": "Cozy Games",
		"headlines":     []any{"Save the festival", "Cozy up"},
		"descriptions":  []any{"Build your town.", "Play free today."},
	}
	if !reflect.DeepEqual(ad, want) {
		t.Errorf("demand_gen_ad = %v, want %v", ad, want)
	}
	if !reflect.DeepEqual(skipped, []string{"cta"}) {
		t.Errorf("skipped = %v, want the field the ad has no place for", skipped)
	}
}

func TestAGoogleDeliverableWithAVideoIsAVideoAd(t *testing.T) {
	r := googleRequest(nil, File{Ref: "v", MediaType: "video/mp4"})
	r.Text["long_headline"] = "A cozy town to build at your pace"

	m, _, err := googleBody(t, r)
	if err != nil {
		t.Fatal(err)
	}

	options := m["options"].(map[string]any)
	if m["placement_key"] != demandGenVideo || !reflect.DeepEqual(options["asset_roles"], []any{"YOUTUBE_VIDEO", "LOGO"}) {
		t.Errorf("placement = %v, roles = %v; want a video ad", m["placement_key"], options["asset_roles"])
	}
	ad := options["demand_gen_ad"].(map[string]any)
	if !reflect.DeepEqual(ad["long_headlines"], []any{"A cozy town to build at your pace"}) {
		t.Errorf("long_headlines = %v", ad["long_headlines"])
	}
}

func TestEachGoogleImageTakesTheSlotOfItsRatio(t *testing.T) {
	r := googleRequest([]string{"1:1", "4:5"}, File{Ref: "a", MediaType: "image/png"}, File{Ref: "b", MediaType: "image/jpeg"})

	m, _, err := googleBody(t, r)
	if err != nil {
		t.Fatal(err)
	}

	roles := m["options"].(map[string]any)["asset_roles"]
	if !reflect.DeepEqual(roles, []any{"SQUARE_MARKETING_IMAGE", "PORTRAIT_MARKETING_IMAGE", "LOGO"}) {
		t.Errorf("asset_roles = %v", roles)
	}
}

func TestAGoogleAdIsRefusedWhatGoogleWouldRefuse(t *testing.T) {
	png := File{Ref: "a", MediaType: "image/png"}
	cases := map[string]struct {
		r      Request
		logos  bool
		reason string
	}{
		"no slot for the ratio":    {googleRequest([]string{"16:9"}, png), true, "no slot for a 16:9 image"},
		"no ratio for the image":   {googleRequest(nil, png), true, "0 aspect ratios for 1 images"},
		"ratios that do not match": {googleRequest([]string{"1:1", "4:5", "9:16"}, png, png), true, "3 aspect ratios for 2 images"},
		"no logo":                  {googleRequest([]string{"1:1"}, png), false, "set logos in config.publish"},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			d := Destination{Account: map[string]any{"customer_id": "3330000000"}}
			if tc.logos {
				d.Logos = []string{uuid.NewString()}
			}
			_, _, err := Body(tc.r, d, make([]uuid.UUID, len(tc.r.Files)))
			if err == nil || !strings.Contains(err.Error(), tc.reason) {
				t.Errorf("err = %v, want one saying %q", err, tc.reason)
			}
		})
	}
}
