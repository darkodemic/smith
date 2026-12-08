package imagerefresh

import (
	"bytes"
	"fmt"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/darkodemic/smith/internal/imagelock"
	"github.com/darkodemic/smith/internal/ops"
)

// ResolvedLock renders the lock with every component a refresh moved away
// from the full build at the version, URL and SHA-256 the image now has
// (ADR-0027 D2.1). It is a record for the operator and for `smith image
// status`, never an input: the next refresh starts again from the lock and
// the image's labels.
func ResolvedLock(lock *imagelock.Lock, outcomes []Outcome, imageID string, now time.Time) ([]byte, error) {
	data, err := yaml.Marshal(lock)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "image lock does not serialize")
	}
	resolved, err := imagelock.Parse(data)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "image lock does not round-trip")
	}
	day := now.UTC().Format("2006-01-02")
	for _, o := range outcomes {
		comp, ok := resolved.Components[o.Component]
		if !ok || o.Release == nil {
			continue
		}
		r := o.Release
		comp.Version, comp.PinnedOn, comp.Verified = r.Version, day, r.Verified
		comp.Source = "image refresh, " + r.Verified
		switch o.Component {
		case Herdr:
			asset := imagelock.Asset{URL: r.URL, SHA256: r.SHA256, Verified: r.Verified}
			comp.Assets = map[string]imagelock.Asset{imagelock.HostAssetKey(): asset}
			comp.ClientAssets = nil
			comp.Protocol, comp.EndpointGeneration = r.Protocol, r.EndpointGeneration
		case HerdrCore:
			asset := imagelock.Asset{URL: r.URL, SHA256: r.SHA256, Verified: r.Verified}
			comp.Assets = map[string]imagelock.Asset{imagelock.HostAssetKey(): asset}
			comp.Generation = r.Generation
		default:
			comp.URL, comp.SHA256 = r.URL, r.SHA256
		}
		resolved.Components[o.Component] = comp
	}
	body, err := yaml.Marshal(resolved)
	if err != nil {
		return nil, ops.Wrap(ops.CategoryInternal, err, "resolved lock does not serialize")
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "# Written by smithd's image refresh (ADR-0027) on %s for image %s.\n", now.UTC().Format(time.RFC3339), imageID)
	out.WriteString("# A record of what the refreshed image carries; the image lock stays the floor and the policy.\n")
	out.Write(body)
	return out.Bytes(), nil
}
