package report

import (
	"encoding/json"
	"fmt"

	"github.com/umpty/layerdust/internal/plan"
	"github.com/umpty/layerdust/internal/stock"
)

type daemonJSON struct {
	Address    string `json:"address"`
	Version    string `json:"version"`
	Driver     string `json:"driver"`
	Containerd bool   `json:"containerd"`
}

type sizesJSON struct {
	Images     int64 `json:"images"`
	Containers int64 `json:"containers"`
	Logs       int64 `json:"logs"`
	Volumes    int64 `json:"volumes"`
	BuildCache int64 `json:"build_cache"`
	Total      int64 `json:"total"`
}

type amountJSON struct {
	FreesAtLeast  int64 `json:"frees_at_least"`
	FreesAtMost   int64 `json:"frees_at_most"`
	UnknownLayers int   `json:"unknown_layers"`
}

type itemJSON struct {
	Kind         stock.Kind `json:"kind"`
	ID           string     `json:"id,omitempty"`
	Name         string     `json:"name"`
	Names        []string   `json:"names,omitempty"`
	OnlyName     bool       `json:"only_name,omitempty"`
	Count        int        `json:"count,omitempty"`
	Reason       string     `json:"reason"`
	FreesAtLeast int64      `json:"frees_at_least"`
	FreesAtMost  int64      `json:"frees_at_most"`
	Removed      bool       `json:"removed"`
	Already      bool       `json:"already,omitempty"`
	Kept         string     `json:"kept,omitempty"`
}

func document(content any) (string, error) {
	text, err := json.Marshal(content)
	if err != nil {
		return "", fmt.Errorf("write JSON: %w", err)
	}

	return string(text) + "\n", nil
}

func (v *View) daemon() daemonJSON {
	return daemonJSON{v.Daemon.Address, v.Daemon.Info.ServerVersion, v.Daemon.Info.Driver, v.Stock.Containerd}
}

func (v *View) sizes() sizesJSON {
	return sizesJSON{
		v.Stock.PartSize(stock.PartImages), v.Stock.PartSize(stock.PartContainers), v.Stock.PartSize(stock.PartLogs),
		v.Stock.PartSize(stock.PartVolumes), v.Stock.PartSize(stock.PartCache), v.Stock.Total(),
	}
}

// limits names the sizes that are an upper limit.
func (v *View) limits() []string {
	limits := []string{}

	for _, part := range []stock.Part{stock.PartContainers, stock.PartVolumes} {
		if v.Stock.UpTo(part) {
			limits = append(limits, string(part))
		}
	}

	if len(limits) > 0 {
		limits = append(limits, "total")
	}

	return limits
}

// full makes an empty list out of none, so that a program always finds a list.
func full[T any](list []T) []T {
	if list == nil {
		return []T{}
	}

	return list
}

// OverviewJSON is the overview for programs.
func (v *View) OverviewJSON() (string, error) {
	return document(struct {
		Daemon     daemonJSON `json:"daemon"`
		Sizes      sizesJSON  `json:"sizes"`
		UpTo       []string   `json:"up_to"`
		Projects   []Project  `json:"projects"`
		Unneeded   amountJSON `json:"unneeded"`
		Unmeasured []string   `json:"unmeasured"`
	}{
		v.daemon(), v.sizes(), v.limits(), full(v.Projects()),
		amountJSON{v.Unneeded.Freed.Low, v.Unneeded.Freed.High, planned(v.Unneeded)},
		full(v.Stock.Unmeasured),
	})
}

// ListJSON is a list for programs.
func (v *View) ListJSON(entries []*Entry) (string, error) {
	return document(struct {
		Daemon     daemonJSON `json:"daemon"`
		Items      []*Entry   `json:"items"`
		Unmeasured []string   `json:"unmeasured"`
	}{v.daemon(), full(entries), full(v.Stock.Unmeasured)})
}

// PlanJSON is a plan for programs, with what became of it when results are given.
func (v *View) PlanJSON(wanted *plan.Plan, results []plan.Result) (string, error) {
	items := make([]itemJSON, 0, len(wanted.Items))

	for index, item := range wanted.Items {
		alone := wanted.Alone(item)
		one := itemJSON{
			Kind: item.Key.Kind, ID: item.Key.ID, Name: item.Title, Names: item.Names, OnlyName: item.OnlyName != "",
			Count: len(item.Records), Reason: item.Reason, FreesAtLeast: alone.Low, FreesAtMost: alone.High,
		}

		if index < len(results) {
			one.Removed = results[index].Kept == nil
			one.Already = results[index].Already

			if !one.Removed {
				one.Kept = results[index].Kept.Error()
			}
		}

		items = append(items, one)
	}

	freed, unknown := wanted.Freed, planned(wanted)
	if len(results) > 0 {
		freed, unknown = wanted.Gone(results)
	}

	return document(struct {
		amountJSON

		Daemon daemonJSON `json:"daemon"`
		Items  []itemJSON `json:"items"`
	}{amountJSON{freed.Low, freed.High, unknown}, v.daemon(), items})
}
