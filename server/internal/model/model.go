// Package model 是 API 与存储层共用的数据结构。
// JSON 字段名与小程序端保持一致（短名压缩是 1.x 的既有约定）。
package model

import "encoding/json"

type Habit struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	Unit      string  `json:"unit"`
	Icon      string  `json:"icon"`
	Color     string  `json:"color"`
	Target    float64 `json:"target"`
	Step      float64 `json:"step"`
	Enabled   bool    `json:"enabled"`
	Sort      int     `json:"sort"`
	UpdatedAt int64   `json:"updatedAt"`
	DeletedAt int64   `json:"deletedAt,omitempty"`
}

type Record struct {
	ID        string  `json:"id"`
	HabitID   string  `json:"habitId"`
	D         string  `json:"d"`
	V         float64 `json:"v"`
	N         string  `json:"n"`
	T         int64   `json:"t"`
	UpdatedAt int64   `json:"updatedAt"`
	DeletedAt int64   `json:"deletedAt,omitempty"`
}

type Task struct {
	ID        string  `json:"id"`
	HabitID   string  `json:"habitId"`
	Enabled   bool    `json:"enabled"`
	Time      string  `json:"time"`
	Days      []int   `json:"days"`
	Value     float64 `json:"value"`
	Note      string  `json:"note"`
	LastRunD  string  `json:"lastRunD"`
	UpdatedAt int64   `json:"updatedAt"`
	DeletedAt int64   `json:"deletedAt,omitempty"`
}

type Blob struct {
	Key       string          `json:"key"`
	JSON      json.RawMessage `json:"json"`
	UpdatedAt int64           `json:"updatedAt"`
}

// Op 是同步推送里的一条操作。idemKey 由客户端生成，用于重试幂等。
type Op struct {
	IdemKey string          `json:"idemKey"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload"`
}

// OpResult 是逐条结果，客户端据此决定是否从 outbox 移除。
type OpResult struct {
	IdemKey string `json:"idemKey"`
	OK      bool   `json:"ok"`
	Seq     int64  `json:"seq,omitempty"`
	Code    string `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

// Pull 是增量拉取结果。DeletedAt > 0 的行是墓碑，客户端据此删除本地副本。
type Pull struct {
	Epoch     int64            `json:"epoch"`
	Since     int64            `json:"since"`
	NextSince int64            `json:"nextSince"`
	HasMore   bool             `json:"hasMore"`
	ServerTime int64           `json:"serverTime"`
	Habits    []Habit          `json:"habits"`
	Records   []Record         `json:"records"`
	Tasks     []Task           `json:"tasks"`
	Blobs     []Blob           `json:"blobs"`
}
