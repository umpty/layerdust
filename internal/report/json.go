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

func amount(freed stock.Range, planned *plan.Plan) amountJSON {
	unknown := 0
	for _, item := range planned.Items {
		unknown += item.Unsized
	}

	return amountJSON{freed.Low, freed.High, unknown}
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
		Projects   []Project  `json:"projects"`
		Unneeded   amountJSON `json:"unneeded"`
		Unmeasured []string   `json:"unmeasured"`
	}{
		v.daemon(),
		sizesJSON{
			v.Stock.PartSize(stock.PartImages), v.Stock.PartSize(stock.PartContainers), v.Stock.PartSize(stock.PartLogs),
			v.Stock.PartSize(stock.PartVolumes), v.Stock.PartSize(stock.PartCache), v.Stock.Total(),
		},
		full(v.Projects()), amount(v.Unneeded.Freed, v.Unneeded), full(v.Stock.Unmeasured),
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
func (v *View) PlanJSON(planned *plan.Plan, results []plan.Result) (string, error) {
	items := make([]itemJSON, 0, len(planned.Items))

	for index, item := range planned.Items {
		alone := planned.Alone(item)
		one := itemJSON{
			Kind: item.Key.Kind, ID: item.Key.ID, Name: item.Title, Names: item.Names, OnlyName: item.OnlyName != "",
			Count: len(item.Records), Reason: item.Reason, FreesAtLeast: alone.Low, FreesAtMost: alone.High,
		}

		if index < len(results) {
			one.Removed = results[index].Kept == nil
			if !one.Removed {
				one.Kept = results[index].Kept.Error()
			}
		}

		items = append(items, one)
	}

	freed := planned.Freed
	if len(results) > 0 {
		freed = Freed(planned, results)
	}

	return document(struct {
		amountJSON

		Daemon daemonJSON `json:"daemon"`
		Items  []itemJSON `json:"items"`
	}{amount(freed, planned), v.daemon(), items})
}

// Freed is what came free after a run.
func Freed(planned *plan.Plan, results []plan.Result) stock.Range {
	gone := make(map[string]bool)

	for _, result := range results {
		if result.Kept == nil {
			gone[string(result.Item.Key.Kind)+result.Item.Key.ID+result.Item.OnlyName] = true
		}
	}

	return planned.Without(func(item *plan.Item) bool {
		return !gone[string(item.Key.Kind)+item.Key.ID+item.OnlyName]
	})
}
