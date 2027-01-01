package handler

import (
	"errors"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"go-backend/internal/http/response"
	"go-backend/internal/store/model"
)

const maxTrafficQuotaGB = 1024 * 1024

// nodeTraffic is a server's traffic in its current period, corrected.
type nodeTraffic struct {
	Up, Down int64
	Start    time.Time
}

// trafficPeriodStart is when the traffic period containing now began: the
// latest reset day (1-31, 0 = the 1st) at midnight in now's location; a
// month shorter than the reset day resets on its last day.
func trafficPeriodStart(resetDay int, now time.Time) time.Time {
	if resetDay < 1 || resetDay > 31 {
		resetDay = 1
	}
	at := func(year int, month time.Month) time.Time {
		last := time.Date(year, month+1, 0, 0, 0, 0, 0, now.Location()).Day()
		return time.Date(year, month, min(resetDay, last), 0, 0, 0, 0, now.Location())
	}
	start := at(now.Year(), now.Month())
	if start.After(now) {
		prev := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location()).AddDate(0, -1, 0)
		start = at(prev.Year(), prev.Month())
	}
	return start
}

func normalizeTrafficCalc(v string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "sum":
		return model.TrafficCalcSum, nil
	case model.TrafficCalcMax:
		return model.TrafficCalcMax, nil
	case model.TrafficCalcUp:
		return model.TrafficCalcUp, nil
	case model.TrafficCalcDown:
		return model.TrafficCalcDown, nil
	}
	return "", errors.New("流量计算方式应为 sum、max、up 或 down")
}

// periodTraffic returns each node's traffic (sent = up, received = down)
// since the start of its own period, with the admin's correction applied.
func (h *Handler) periodTraffic(nodes []model.Node, now time.Time) (map[int64]nodeTraffic, error) {
	out := make(map[int64]nodeTraffic, len(nodes))
	if len(nodes) == 0 {
		return out, nil
	}
	starts := make(map[int64]time.Time, len(nodes))
	byPeriod := make(map[int64][]int64)
	for _, n := range nodes {
		start := trafficPeriodStart(n.TrafficResetDay, now)
		starts[n.ID] = start
		ms := start.UnixMilli()
		byPeriod[ms] = append(byPeriod[ms], n.ID)
	}
	totals := make(map[int64]map[int64][2]int64, len(byPeriod))
	for ms, ids := range byPeriod {
		sums, err := h.repo.NodeTrafficSinceForNodes(ms, ids)
		if err != nil {
			return nil, err
		}
		totals[ms] = sums
	}
	for _, n := range nodes {
		start := starts[n.ID]
		ms := start.UnixMilli()
		t := totals[ms][n.ID]
		v := nodeTraffic{Up: t[1], Down: t[0], Start: start}
		if n.TrafficAdjustPeriod == ms {
			v.Up = max(v.Up+n.TrafficAdjustUp, 0)
			v.Down = max(v.Down+n.TrafficAdjustDown, 0)
		}
		out[n.ID] = v
	}
	return out, nil
}

func (h *Handler) applyNodeTrafficPlanRequest(nodeID int64, req map[string]interface{}, now int64) error {
	updates := map[string]interface{}{}
	if v, ok := req["trafficGuard"]; ok {
		enabled, ok := v.(bool)
		if !ok {
			return errors.New("超额自动暂停需要布尔值")
		}
		updates["traffic_guard"] = enabled
	}
	if v, ok := req["trafficQuotaGb"]; ok {
		quota := asInt64(v, -1)
		if quota < 0 || quota > maxTrafficQuotaGB {
			return errors.New("每月流量额度应为不小于 0 的整数（GB），0 为不限")
		}
		updates["traffic_quota_gb"] = quota
	}
	if v, ok := req["trafficCalc"]; ok {
		calc, err := normalizeTrafficCalc(asString(v))
		if err != nil {
			return err
		}
		updates["traffic_calc"] = calc
	}
	if v, ok := req["trafficResetDay"]; ok {
		day := asInt(v, -1)
		if day < 0 || day > 31 {
			return errors.New("每月重置日应在 1 到 31 之间")
		}
		updates["traffic_reset_day"] = day
	}
	if len(updates) > 0 {
		updates["updated_time"] = now
		if err := h.repo.UpdateNodeColumns(nodeID, updates); err != nil {
			return err
		}
	}
	if v, ok := req["trafficCorrection"]; ok && v != nil {
		c, ok := v.(map[string]interface{})
		if !ok {
			return errors.New("流量校正格式错误")
		}
		if err := h.correctNodeTraffic(nodeID, c, time.UnixMilli(now)); err != nil {
			return err
		}
	}
	return nil
}

func (h *Handler) correctNodeTraffic(nodeID int64, c map[string]interface{}, now time.Time) error {
	node, err := h.repo.GetNodeByID(nodeID)
	if err != nil || node == nil {
		return errors.New("服务器不存在")
	}
	gb := func(key string) (int64, bool, error) {
		v, ok := c[key]
		if !ok || v == nil || asString(v) == "" {
			return 0, false, nil
		}
		f := asFloat(v, -1)
		if f < 0 || f > maxTrafficQuotaGB || math.IsNaN(f) {
			return 0, false, errors.New("校正的流量应为不小于 0 的数字（GB）")
		}
		return int64(math.Round(f * (1 << 30))), true, nil
	}
	up, setUp, err := gb("upGb")
	if err != nil {
		return err
	}
	down, setDown, err := gb("downGb")
	if err != nil {
		return err
	}
	if !setUp && !setDown {
		return nil
	}
	n := *node
	n.TrafficAdjustUp, n.TrafficAdjustDown, n.TrafficAdjustPeriod = 0, 0, 0
	raw, err := h.periodTraffic([]model.Node{n}, now.In(time.Local))
	if err != nil {
		return err
	}
	counted := raw[nodeID]
	updates := map[string]interface{}{"traffic_adjust_period": counted.Start.UnixMilli()}
	keep := node.TrafficAdjustPeriod == counted.Start.UnixMilli()
	updates["traffic_adjust_up"] = map[bool]int64{true: node.TrafficAdjustUp, false: 0}[keep]
	updates["traffic_adjust_down"] = map[bool]int64{true: node.TrafficAdjustDown, false: 0}[keep]
	if setUp {
		updates["traffic_adjust_up"] = up - counted.Up
	}
	if setDown {
		updates["traffic_adjust_down"] = down - counted.Down
	}
	return h.repo.UpdateNodeColumns(nodeID, updates)
}

// nodeTrafficMonth returns each node's traffic in its current period (since
// its reset day, the 1st by default), for the node list: {"<id>": [in, out]}.
func (h *Handler) nodeTrafficMonth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		response.WriteJSON(w, response.ErrDefault("请求失败"))
		return
	}
	var req struct {
		TZOffset int `json:"tzOffset"`
	}
	if err := decodeJSON(r.Body, &req); err != nil {
		response.WriteJSON(w, response.ErrDefault("请求参数错误"))
		return
	}
	nodes, err := h.repo.ListNodeTrafficPlans()
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	traffic, err := h.periodTraffic(nodes, time.Now())
	if err != nil {
		response.WriteJSON(w, response.Err(-2, err.Error()))
		return
	}
	out := make(map[string][2]int64, len(traffic))
	for id, v := range traffic {
		out[strconv.FormatInt(id, 10)] = [2]int64{v.Down, v.Up}
	}
	response.WriteJSON(w, response.OK(out))
}
