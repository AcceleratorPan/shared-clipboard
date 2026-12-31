// Package proto holds what the server and the agent must agree on.
package proto

import "time"

// Sizes in bytes; see SPEC.md section 2.
const (
	TotalLimit  = 200_000_000
	FilesBudget = 190_000_000
	MaxFiles    = 189_000_000
	MaxText     = 4_000_000
	MaxInline   = 4 << 20
	SmallFiles  = 1_000_000
	AutoLimit   = 20_000_000
)

type Channel string

const (
	Text  Channel = "text"
	Files Channel = "files"
)

const (
	HeaderHandled = "Sclip-Handled" // connect: highest order the device has dealt with
	HeaderPaused  = "Sclip-Paused"  // connect: 1 or 0
	HeaderAge     = "Sclip-Age"     // PUT: microseconds since the copy
	HeaderSeq     = "Sclip-Seq"     // PUT: rises with every copy of the device
	HeaderMeta    = "Sclip-Meta"    // PUT: base64url (unpadded) JSON of FilesMeta
)

// FilesMeta describes a files upload.
type FilesMeta struct {
	Names   []string `json:"names"`    // up to 3 top-level names
	Count   int      `json:"count"`    // top-level entries
	RawSize int64    `json:"raw_size"` // uncompressed bytes
}

// Item describes a stored item. Size is the payload length; it is filled in
// for messages and is not part of the header in the item file. It is 0 for an
// upload in progress.
type Item struct {
	Order      int64     `json:"order"`
	ID         string    `json:"id"`
	CreatedAt  time.Time `json:"created_at"`
	DeviceID   string    `json:"device_id"`
	DeviceName string    `json:"device_name"`
	Size       int64     `json:"size,omitempty"`
	*FilesMeta           // files only
}

// State is everything the server holds. Incoming is a large files upload in progress.
type State struct {
	Text     *Item `json:"text,omitempty"`
	Files    *Item `json:"files,omitempty"`
	Incoming *Item `json:"incoming,omitempty"`
}

type PairRequest struct {
	Secret string `json:"secret"` // base64url, unpadded
	Name   string `json:"name"`
}

type PairResponse struct {
	DeviceID string `json:"device_id"`
	Token    string `json:"token"` // "<device id>.<secret>", used as is in Authorization: Bearer
}

type OrderResponse struct {
	Order int64 `json:"order"`
}

// Error is the body of every error reply. The device fields are set on 409,
// and Status only on the control connection.
type Error struct {
	Status     int    `json:"status,omitempty"`
	Error      string `json:"error"`
	DeviceID   string `json:"device_id,omitempty"`
	DeviceName string `json:"device_name,omitempty"`
}
