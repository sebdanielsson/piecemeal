package qbit

import (
	"net/http"
	"net/url"
	"testing"
)

func (e *env) torrentLimit(download bool, hashes string) map[string]int64 {
	e.t.Helper()
	path := "torrents/uploadLimit"
	if download {
		path = "torrents/downloadLimit"
	}
	var out map[string]int64
	e.get(path+"?hashes="+hashes).json(e.t, &out)
	return out
}

func TestTorrentSpeedLimits(t *testing.T) {
	e := newEnv(t)
	e.login()
	const h1 = "1111111111111111111111111111111111111111"
	const h2 = "2222222222222222222222222222222222222222"

	// add takes dlLimit and upLimit in bytes per second; -1 is none.
	expect(t, "add", e.post("torrents/add", url.Values{
		"urls": {"magnet:?xt=urn:btih:" + h1}, "stopped": {"true"}, "dlLimit": {"5000"}, "upLimit": {"-1"},
	}), http.StatusOK)
	e.addMagnet(h2, url.Values{})
	if tor := e.info(h1); tor.DlLimit != 5000 || tor.UpLimit != 0 {
		t.Fatalf("after add: dl_limit %d, up_limit %d", tor.DlLimit, tor.UpLimit)
	}
	if got := e.torrentLimit(true, h1+"|"+h2); got[h1] != 5000 || got[h2] != 0 || len(got) != 2 {
		t.Fatalf("downloadLimit: %v", got)
	}

	// The setters change one limit each, unrounded, for "all" too.
	expect(t, "setUploadLimit", e.post("torrents/setUploadLimit", url.Values{"hashes": {"all"}, "limit": {"3000"}}), http.StatusOK)
	if got := e.torrentLimit(false, "all"); got[h1] != 3000 || got[h2] != 3000 {
		t.Fatalf("uploadLimit: %v", got)
	}
	if tor := e.info(h1); tor.DlLimit != 5000 || tor.UpLimit != 3000 {
		t.Fatalf("after setUploadLimit: dl_limit %d, up_limit %d", tor.DlLimit, tor.UpLimit)
	}
	var props map[string]any
	e.get("torrents/properties?hash="+h1).json(t, &props)
	if props["dl_limit"] != 5000.0 || props["up_limit"] != 3000.0 {
		t.Fatalf("properties: dl_limit %v, up_limit %v", props["dl_limit"], props["up_limit"])
	}
	// 0, a negative number or one qBittorrent can't read is none.
	for _, limit := range []string{"0", "-1", "fast"} {
		expect(t, "setDownloadLimit "+limit, e.post("torrents/setDownloadLimit", url.Values{"hashes": {h1}, "limit": {"7000"}}), http.StatusOK)
		expect(t, "setDownloadLimit "+limit, e.post("torrents/setDownloadLimit", url.Values{"hashes": {h1}, "limit": {limit}}), http.StatusOK)
		if tor := e.info(h1); tor.DlLimit != 0 {
			t.Fatalf("after setDownloadLimit %s: %d", limit, tor.DlLimit)
		}
	}
	e.get("torrents/properties?hash="+h1).json(t, &props)
	if props["dl_limit"] != -1.0 {
		t.Fatalf("properties without a limit: dl_limit %v", props["dl_limit"])
	}
	expect(t, "setDownloadLimit without a limit", e.post("torrents/setDownloadLimit", url.Values{"hashes": {h1}}), http.StatusBadRequest)
	expect(t, "setDownloadLimit unknown hash", e.post("torrents/setDownloadLimit", url.Values{
		"hashes": {"3333333333333333333333333333333333333333"}, "limit": {"1"},
	}), http.StatusOK)
	if f := e.maindata(0).Torrents[h2]; f["up_limit"] != 3000.0 || f["dl_limit"] != 0.0 {
		t.Fatalf("maindata: up_limit %v, dl_limit %v", f["up_limit"], f["dl_limit"])
	}
}

func TestSuperSeeding(t *testing.T) {
	e := newEnv(t)
	e.login()
	const h1 = "1111111111111111111111111111111111111111"
	e.addMagnet(h1, url.Values{})
	if e.info(h1).SuperSeeding {
		t.Fatal("super seeding on a new torrent")
	}
	expect(t, "setSuperSeeding", e.post("torrents/setSuperSeeding", url.Values{"hashes": {h1}, "value": {"true"}}), http.StatusOK)
	if !e.info(h1).SuperSeeding {
		t.Fatal("not super seeding after setSuperSeeding")
	}
	if f := e.maindata(0).Torrents[h1]; f["super_seeding"] != true {
		t.Fatalf("maindata: super_seeding %v", f["super_seeding"])
	}
	expect(t, "setSuperSeeding off", e.post("torrents/setSuperSeeding", url.Values{"hashes": {"all"}, "value": {"nope"}}), http.StatusOK)
	if e.info(h1).SuperSeeding {
		t.Fatal("still super seeding")
	}
	expect(t, "setSuperSeeding without a value", e.post("torrents/setSuperSeeding", url.Values{"hashes": {h1}}), http.StatusBadRequest)

	// The global share limit action: max_ratio_act 2.
	expect(t, "max_ratio_act 2", e.setPreferences(map[string]any{"max_ratio_act": 2}), http.StatusOK)
	if p := e.preferences(); p["max_ratio_act"] != 2.0 {
		t.Fatalf("max_ratio_act: %v", p["max_ratio_act"])
	}
}
