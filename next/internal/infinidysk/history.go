package infinidysk

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// UpstreamContract pins the InfiniDysk source this adapter follows. It is
// static evidence, not proof that a deployed server matches.
const UpstreamContract = "infinidysk/infinidysk v2.1.0 (7a73e753ef6e69a7aa679c2d6f80ae07a5636569), sab.rs list_history/reported"

// FolderGone is InfiniDysk's message for a completed job whose folder no
// longer exists. It reports such a job as Failed, but the release did not
// fail: the storage view changed. Callers must not blame the release.
const FolderGone = "Download folder no longer exists."

var nzoUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

type HistorySlot struct {
	ID          string `json:"nzo_id"`
	NZBName     string `json:"nzb_name"`
	Status      string `json:"status"`
	Storage     string `json:"storage"`
	FailMessage string `json:"fail_message"`
	Bytes       int64  `json:"bytes"`
}

// HistoryByID reads one exact receipt with InfiniDysk's nzo_ids filter
// (job IDs are UUIDs). found=false means the job is not in history: it may
// still be queued or importing; absence is never failure evidence.
func (c *Client) HistoryByID(ctx context.Context, id string) (HistorySlot, bool, error) {
	if !nzoUUID.MatchString(id) {
		return HistorySlot{}, false, &Fault{Kind: Contract}
	}
	u, _ := url.Parse(c.requestURL(url.Values{"mode": {"history"}, "nzo_ids": {id}, "start": {"0"}, "pageSize": {"2"}}))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return HistorySlot{}, false, err
	}
	req.Header.Set("Accept", "application/json")
	data, err := c.do(req)
	if err != nil {
		return HistorySlot{}, false, err
	}
	var body struct {
		Status  *bool `json:"status"`
		History *struct {
			Slots *[]HistorySlot `json:"slots"`
			Total *int           `json:"noofslots"`
		} `json:"history"`
	}
	if json.Unmarshal(data, &body) != nil || (body.Status != nil && !*body.Status) || body.History == nil || body.History.Slots == nil {
		return HistorySlot{}, false, &Fault{Kind: Contract}
	}
	slots := *body.History.Slots
	if body.History.Total != nil && *body.History.Total != len(slots) {
		return HistorySlot{}, false, &Fault{Kind: Contract}
	}
	switch {
	case len(slots) == 0:
		return HistorySlot{}, false, nil
	case len(slots) > 1 || slots[0].ID != id || slots[0].Bytes < 0:
		return HistorySlot{}, false, &Fault{Kind: Contract}
	}
	switch slots[0].Status {
	case "Completed":
		if strings.TrimSpace(slots[0].Storage) == "" || slots[0].FailMessage != "" {
			return HistorySlot{}, false, &Fault{Kind: Contract}
		}
	case "Failed":
	default:
		return HistorySlot{}, false, &Fault{Kind: Contract}
	}
	return slots[0], true, nil
}
