package library

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// DJIName is what a DJI file name says about the file, as in
// DJI_20260721225055_0004_D_002.MP4:
//
//	DJI_<record start, local time>_<record number>_<lens>[_<segment index>]
//
// Every segment of one recording shares the time stamp and record number;
// the last "_" field, when numeric, is the segment's position in it.
type DJIName struct {
	OK         bool
	RecordTime time.Time // local time from the name
	RecordNo   int       // e.g. 4 for "0004"
	SegIndex   int       // 1-based; 1 when the name has no numeric suffix
	// GroupKey is shared by all segments of one recording: the base name
	// without the segment index and extension.
	GroupKey string
}

// ParseDJIName parses a DJI file name. Names that do not follow the pattern
// return OK == false, with GroupKey set to the base name so the file stands
// alone.
func ParseDJIName(fileName string, loc *time.Location) DJIName {
	base := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	n := DJIName{GroupKey: base, SegIndex: 1}
	parts := strings.Split(base, "_")
	if len(parts) < 3 || !strings.EqualFold(parts[0], "DJI") || len(parts[1]) != 14 {
		return n
	}
	t, err := time.ParseInLocation("20060102150405", parts[1], loc)
	if err != nil {
		return n
	}
	recNo, err := strconv.Atoi(parts[2])
	if err != nil {
		return n
	}
	n.OK = true
	n.RecordTime = t
	n.RecordNo = recNo
	last := parts[len(parts)-1]
	if len(parts) > 3 {
		if idx, err := strconv.Atoi(last); err == nil {
			n.SegIndex = idx
			n.GroupKey = strings.Join(parts[:len(parts)-1], "_")
		}
	}
	return n
}
