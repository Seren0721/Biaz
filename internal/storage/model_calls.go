package storage

import (
	"baiz/internal/agent/contract"
	"baiz/internal/localtime"
	"encoding/json"
)

func (r *Runtime) InterruptModelCalls(session string) error {
	_, err := r.DB.Exec(`UPDATE model_calls SET body=json_set(body,'$.status','interrupted','$.error','宿主中断；保留已保存的请求与部分响应，不自动重放','$.ended_at',?) WHERE (?='' OR session_id=?) AND json_extract(body,'$.status')='running'`, localtime.Stamp(), session, session)
	return err
}

type ModelCall struct {
	RejectedResponse string             `json:"rejected_response,omitempty"`
	ID               string             `json:"id"`
	TaskID           string             `json:"task_id"`
	SessionID        string             `json:"session_id"`
	TurnID           string             `json:"turn_id"`
	RoleID           string             `json:"role_id,omitempty"`
	Model            string             `json:"model"`
	Operation        string             `json:"operation"`
	Status           string             `json:"status"`
	StartedAt        string             `json:"started_at"`
	EndedAt          string             `json:"ended_at,omitempty"`
	DurationMS       int64              `json:"duration_ms"`
	FirstTokenMS     *int64             `json:"first_token_ms,omitempty"`
	Request          *contract.Request  `json:"request,omitempty"`
	Response         *contract.Response `json:"response,omitempty"`
	Partial          string             `json:"partial,omitempty"`
	Usage            contract.Usage     `json:"usage"`
	Error            string             `json:"error,omitempty"`
}

func (r *Runtime) LatestTaskSnapshot(taskID string) (ModelCall, error) {
	var c ModelCall
	var raw []byte
	err := r.DB.QueryRow(`SELECT c.body FROM model_calls c JOIN agent_sessions s ON s.id=c.session_id WHERE c.task_id=? AND json_extract(c.body,'$.operation')='turn' AND coalesce(json_extract(s.body,'$.parent_id'),'')='' AND coalesce(json_extract(c.body,'$.role_id'),'') NOT IN ('side-question','report-writer','intel-recorder','guard-auditor') ORDER BY c.started_at DESC,c.id DESC LIMIT 1`, taskID).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	return c, err
}

func (r *Runtime) SaveModelCall(c ModelCall) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	_, err = r.DB.Exec(`INSERT INTO model_calls(id,task_id,session_id,started_at,body) VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body`, c.ID, c.TaskID, c.SessionID, c.StartedAt, raw)
	return err
}
func (r *Runtime) ModelCall(id string) (ModelCall, error) {
	var c ModelCall
	var raw []byte
	err := r.DB.QueryRow("SELECT body FROM model_calls WHERE id=?", id).Scan(&raw)
	if err == nil {
		err = json.Unmarshal(raw, &c)
	}
	return c, err
}
func (r *Runtime) ModelCalls(task, session string, limit, offset int) ([]ModelCall, error) {
	limit = min(max(limit, 1), 100)
	offset = max(offset, 0)
	rows, err := r.DB.Query(`SELECT json_remove(CAST(body AS TEXT),'$.request','$.response','$.partial','$.rejected_response') FROM model_calls WHERE (?='' OR task_id=?) AND (?='' OR session_id=?) ORDER BY started_at DESC,id DESC LIMIT ? OFFSET ?`, task, task, session, session, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ModelCall{}
	for rows.Next() {
		var raw []byte
		var c ModelCall
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		c.Request = nil
		c.Response = nil
		c.Partial = ""
		c.RejectedResponse = ""
		out = append(out, c)
	}
	return out, rows.Err()
}
