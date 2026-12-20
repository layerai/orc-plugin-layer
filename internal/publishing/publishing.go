// Package publishing turns an orc publish request into a Layer channel
// export: the files of one deliverable instance, sent to the account its
// target is configured for, under orc's creative name. Layer puts it on the
// network in the background; the export's status says when it is there.
//
// A meta.* deliverable becomes a paused ad in the configured ad set, for its
// owners to turn on in Ads Manager; a google_ads.* one a paused Demand Gen ad
// in the configured ad group, for its owners to turn on in Google Ads.
package publishing

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/google/uuid"
	"github.com/oapi-codegen/nullable"

	"github.com/layerai/layer-go/api"
)

// Targets are the orc target patterns the plugin publishes to.
var Targets = []string{"meta.*", "google_ads.*"}

// network is what the plugin knows of an orc network: the Layer channel it
// publishes to, and the placement an export goes on there (a Google ad's is
// its kind's, set by googleAd).
type network struct {
	channel   api.Channel
	placement string
	name      string
}

// networks are the orc networks the plugin publishes to. Meta sets where an ad
// runs on its ad set, so every Meta ad goes on Layer's one generic placement.
var networks = map[string]network{
	"meta":       {channel: api.ChannelMetaAds, placement: "meta_ads:generic", name: "Meta ads"},
	"google_ads": {channel: api.ChannelGoogleAds, name: "Google Ads"},
}

// copyFields maps orc's text fields to Layer's copy fields.
var copyFields = map[string]string{
	"primary_text": "primary_text",
	"headline":     "title",
	"title":        "title",
	"description":  "description",
}

// Destination is where a target's deliverables go, as config.publish sets
// it: the account, following the channel's account schema (a Meta ad set is
// {ad_account_id: act_<id>, ad_set_id}; a Google Ads ad group
// {customer_id, campaign_id, ad_group_id}), the channel's options (a Meta
// ad's page_id; a Google ad's demand_gen_ad defaults), the link an ad leads
// to, and, on Google Ads, the Layer file IDs of the logos each ad shows.
type Destination struct {
	Account map[string]any `json:"account"`
	Options map[string]any `json:"options,omitempty"`
	Link    string         `json:"link,omitempty"`
	Logos   []string       `json:"logos,omitempty"`
}

// Config maps target patterns (meta.reels, meta.*, *) to destinations.
type Config map[string]Destination

// ParseConfig reads config.publish, as JSON.
func ParseConfig(raw string) (Config, error) {
	if strings.TrimSpace(raw) == "" {
		return Config{}, nil
	}

	var c Config
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("config.publish must map target patterns to {account, options, link, logos}: %w", err)
	}

	for pattern, d := range c {
		if !validPattern(pattern) {
			return nil, fmt.Errorf("config.publish[%q] must be a target (meta.reels), a network (meta.*) or *", pattern)
		}
		if len(d.Account) == 0 {
			return nil, fmt.Errorf("config.publish[%q] names no account: set account, such as {ad_account_id: act_<id>, ad_set_id: <id>} for Meta, or {customer_id, campaign_id, ad_group_id} for Google Ads", pattern)
		}
	}

	return c, nil
}

func validPattern(p string) bool {
	if p == "*" {
		return true
	}
	network, rest, ok := strings.Cut(p, ".")

	return ok && network != "" && rest != "" && !strings.Contains(network, "*") && (rest == "*" || !strings.Contains(rest, "*"))
}

// For returns a target's destination: the target's own entry, else its
// network's (meta.*), else *.
func (c Config) For(target string) (Destination, error) {
	network, _, _ := strings.Cut(target, ".")
	for _, key := range []string{target, network + ".*", "*"} {
		if d, ok := c[key]; ok {
			return d, nil
		}
	}

	return Destination{}, fmt.Errorf("config.publish has no destination for %s: add one under %q or %q", target, target, network+".*")
}

// Request is the part of orc's publish request the plugin reads, by its JSON
// fields.
type Request struct {
	Deliverable string            `json:"deliverable"`
	Hash        string            `json:"hash"`
	Creative    string            `json:"creative_name"`
	Target      Target            `json:"target"`
	Files       []File            `json:"files"`
	Text        map[string]string `json:"text"`
	Previous    *Published        `json:"previous"`
}

// Target is the deliverable's target, and the aspect ratios its spec sets,
// which give a Google ad's images their slots.
type Target struct {
	ID           string   `json:"id"`
	Network      string   `json:"network"`
	AspectRatios []string `json:"aspect_ratios"`
}

// File is one built file; ID is its Layer file ID, when orc holds one.
type File struct {
	Ref       string `json:"ref"`
	Size      int64  `json:"size"`
	MediaType string `json:"media_type"`
	ID        string `json:"id"`
}

// Published is what the plugin published before: a channel export's ID.
type Published struct {
	ExternalID string `json:"external_id"`
}

// Network returns the network a request's target is on.
func (r Request) Network() string {
	if r.Target.Network != "" {
		return r.Target.Network
	}
	network, _, _ := strings.Cut(r.Target.ID, ".")

	return network
}

// Check refuses a request the plugin cannot publish: a target on a network
// it does not publish to, or one with no files.
func (r Request) Check() error {
	if _, ok := networks[r.Network()]; !ok {
		return fmt.Errorf("%s: Layer publishes to %s, not to %s", r.Deliverable, strings.Join(Targets, ", "), r.Target.ID)
	}
	if len(r.Files) == 0 {
		return fmt.Errorf("%s: no built files to publish", r.Deliverable)
	}

	return nil
}

// Body builds the channel export for a request, with the Layer IDs of its
// files in order. A previous version is named in replaces_id, so Layer
// retires it once the new one is up.
func Body(r Request, d Destination, fileIDs []uuid.UUID) (api.PublishBody, []string, error) {
	n := networks[r.Network()]

	body := api.PublishBody{
		Channel:     n.channel,
		Account:     d.Account,
		FileIds:     fileIDs,
		Name:        nullable.NewNullableWithValue(r.Creative),
		IsPublished: ptr(false),
	}
	if d.Link != "" {
		body.Link = nullable.NewNullableWithValue(d.Link)
	}

	var skipped []string
	if n.channel == api.ChannelGoogleAds {
		var err error
		if skipped, err = googleAd(r, d, fileIDs, &body); err != nil {
			return body, nil, err
		}
	} else {
		body.PlacementKey = nullable.NewNullableWithValue(n.placement)
		if len(d.Options) > 0 {
			body.Options = &d.Options
		}
		var copyTexts *api.CopyBody
		if copyTexts, skipped = Copy(r.Text); copyTexts != nil {
			body.CopyTexts = copyTexts
		}
	}

	if r.Previous != nil && r.Previous.ExternalID != "" {
		previous, err := uuid.Parse(r.Previous.ExternalID)
		if err != nil {
			return body, skipped, fmt.Errorf("%s: the previous version's ID %q is not a Layer channel export ID", r.Deliverable, r.Previous.ExternalID)
		}
		body.ReplacesId = nullable.NewNullableWithValue(previous)
	}

	return body, skipped, nil
}

// Copy maps orc's text fields to Layer's copy, and returns the fields Layer
// has no place for.
func Copy(text map[string]string) (*api.CopyBody, []string) {
	var (
		body    api.CopyBody
		set     bool
		skipped []string
	)

	keys := make([]string, 0, len(text))
	for k := range text {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	for _, k := range keys {
		v := text[k]
		if v == "" {
			continue
		}

		switch copyFields[k] {
		case "primary_text":
			body.PrimaryText = nullable.NewNullableWithValue(v)
		case "title":
			body.Title = nullable.NewNullableWithValue(v)
		case "description":
			body.Description = nullable.NewNullableWithValue(v)
		default:
			skipped = append(skipped, k)
			continue
		}
		set = true
	}

	if !set {
		return nil, skipped
	}

	return &body, skipped
}

// NetworkName is how a request's network is named to a person, like Meta ads.
func (r Request) NetworkName() string {
	return networks[r.Network()].name
}

// IdempotencyKey names one publication of one version, so a retried publish
// returns the first channel export instead of making a second ad.
func IdempotencyKey(r Request) string {
	sum := sha256.Sum256([]byte(r.Deliverable + "\n" + r.Hash + "\n" + r.Creative))

	return "orc-publish-" + hex.EncodeToString(sum[:16])
}

// RetireKey names the retirement of one channel export.
func RetireKey(exportID string) string {
	sum := sha256.Sum256([]byte("retire\n" + exportID))

	return "orc-retire-" + hex.EncodeToString(sum[:16])
}

// Outcome is where a channel export stands, as orc's publisher reports it.
type Outcome struct {
	// Done is true once the export is on the network; ExternalID and URL
	// then say what it is, and Name what the network calls it: the creative
	// name with the export's code appended.
	Done       bool
	ExternalID string
	URL        string
	Name       string

	// Err is why it will never be published.
	Err error
}

// Status reads a channel export.
func Status(out api.ChannelExportOutput) Outcome {
	id := out.ChannelExportId.String()

	switch out.Status {
	case api.PublishStatusPending:
		return Outcome{}
	case api.PublishStatusPublished:
		url, _ := out.Url.Get()
		name, _ := out.Name.Get()
		return Outcome{Done: true, ExternalID: id, URL: url, Name: name}
	case api.PublishStatusFailed:
		reason, _ := out.Error.Get()
		if reason == "" {
			reason = "Layer gave no reason"
		}
		return Outcome{Err: fmt.Errorf("channel export %s failed: %s", id, reason)}
	case api.PublishStatusRetiring, api.PublishStatusRetired:
		return Outcome{Err: fmt.Errorf("channel export %s was taken down (%s) before orc saw it published", id, out.Status)}
	}

	return Outcome{Err: fmt.Errorf("channel export %s is in a status this plugin does not know: %q", id, out.Status)}
}

func ptr[T any](v T) *T {
	return &v
}
