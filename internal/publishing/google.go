package publishing

import (
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/layerai/layer-go/api"
)

// A google_ads.* deliverable becomes a paused Demand Gen ad in the ad group
// config.publish names: a video ad when it has a video, else an image ad.
// Layer refuses what Google would (a missing logo, a headline too long) before
// any file goes up, with words that say what to fix.
const (
	demandGenImage = "google_ads:demand_gen_image"
	demandGenVideo = "google_ads:demand_gen_video"
)

// Google's limits on a Demand Gen ad's text: 5 of each.
const maxTexts = 5

// imageRoles maps a target's aspect ratio to the slot Google gives an image
// of it in a Demand Gen ad.
var imageRoles = map[string]string{
	"1.91:1": "MARKETING_IMAGE",
	"1:1":    "SQUARE_MARKETING_IMAGE",
	"4:5":    "PORTRAIT_MARKETING_IMAGE",
	"9:16":   "TALL_PORTRAIT_MARKETING_IMAGE",
}

// googleTexts maps orc's text fields to a Demand Gen ad's: each orc field
// adds its text to the ad's list, ahead of the defaults config.publish sets.
var googleTexts = map[string]string{
	"headline":      "headlines",
	"title":         "headlines",
	"description":   "descriptions",
	"primary_text":  "descriptions",
	"long_headline": "long_headlines",
}

// googleAd fills in a Demand Gen ad: its placement, each file's slot, the
// logos config.publish names after the files, and the ad's text, which
// config.publish's options.demand_gen_ad sets defaults for (business_name,
// final_url, headlines...). It returns the orc text fields the ad has no
// place for.
func googleAd(r Request, d Destination, fileIDs []uuid.UUID, body *api.PublishBody) ([]string, error) {
	roles, isVideo, err := googleRoles(r)
	if err != nil {
		return nil, err
	}
	if len(d.Logos) == 0 {
		return nil, fmt.Errorf("%s: a Demand Gen ad shows 1 to 5 square logos: set logos in config.publish for %s, as Layer file IDs", r.Deliverable, r.Target.ID)
	}
	for _, logo := range d.Logos {
		id, err := uuid.Parse(logo)
		if err != nil {
			return nil, fmt.Errorf("%s: logo %q in config.publish is not a Layer file ID", r.Deliverable, logo)
		}
		fileIDs = append(fileIDs, id)
		roles = append(roles, "LOGO")
	}

	ad := map[string]any{}
	if defaults, ok := d.Options["demand_gen_ad"].(map[string]any); ok {
		for k, v := range defaults {
			ad[k] = v
		}
	}
	ad["name"] = r.Creative
	if _, ok := ad["final_url"]; !ok && d.Link != "" {
		ad["final_url"] = d.Link
	}
	skipped := addTexts(ad, r.Text, isVideo)

	options := make(map[string]any, len(d.Options)+2)
	for k, v := range d.Options {
		options[k] = v
	}
	options["asset_roles"] = roles
	options["demand_gen_ad"] = ad

	placement := demandGenImage
	if isVideo {
		placement = demandGenVideo
	}
	body.PlacementKey = nullable.NewNullableWithValue(placement)
	body.FileIds = fileIDs
	body.Options = &options

	return skipped, nil
}

// googleRoles gives each file its slot: a video fills YOUTUBE_VIDEO, an image
// the slot of the target's aspect ratio (one for every image, or one per
// image in order).
func googleRoles(r Request) ([]string, bool, error) {
	var (
		roles  []string
		images int
		video  bool
	)
	for _, f := range r.Files {
		if strings.HasPrefix(f.MediaType, "video/") {
			video = true
			continue
		}
		images++
	}

	ratios := r.Target.AspectRatios
	if images > 0 && len(ratios) != 1 && len(ratios) != images {
		return nil, false, fmt.Errorf("%s: %s sets %d aspect ratios for %d images: Google needs each image's slot, so set one ratio, or one per image", r.Deliverable, r.Target.ID, len(ratios), images)
	}

	image := 0
	for _, f := range r.Files {
		if strings.HasPrefix(f.MediaType, "video/") {
			roles = append(roles, "YOUTUBE_VIDEO")
			continue
		}
		ratio := ratios[0]
		if len(ratios) > 1 {
			ratio = ratios[image]
		}
		image++

		role, ok := imageRoles[ratio]
		if !ok {
			return nil, false, fmt.Errorf("%s: a Demand Gen ad has no slot for a %s image (%s): use 1.91:1, 1:1, 4:5 or 9:16", r.Deliverable, ratio, r.Target.ID)
		}
		roles = append(roles, role)
	}

	return roles, video, nil
}

// addTexts puts orc's text ahead of the defaults in each of the ad's lists,
// once each, 5 at most, and returns the fields with no place. Only a video ad
// takes long headlines.
func addTexts(ad map[string]any, text map[string]string, isVideo bool) []string {
	keys := make([]string, 0, len(text))
	for k := range text {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var skipped []string
	added := map[string][]string{}
	for _, k := range keys {
		v := strings.TrimSpace(text[k])
		if v == "" {
			continue
		}
		field, ok := googleTexts[k]
		if !ok || (field == "long_headlines" && !isVideo) {
			skipped = append(skipped, k)
			continue
		}
		added[field] = append(added[field], v)
	}

	for field, texts := range added {
		for _, v := range textList(ad[field]) {
			if !slices.Contains(texts, v) {
				texts = append(texts, v)
			}
		}
		ad[field] = texts[:min(len(texts), maxTexts)]
	}

	return skipped
}

// textList reads a list of text from config, as JSON decodes it.
func textList(v any) []string {
	list, _ := v.([]any)
	out := make([]string, 0, len(list))
	for _, each := range list {
		if s, ok := each.(string); ok {
			out = append(out, s)
		}
	}

	return out
}
