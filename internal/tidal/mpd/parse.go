package mpd

import (
	"encoding/xml"
	"fmt"
	"io"
	"strings"
)

type MPD struct {
	XMLName                   xml.Name `xml:"MPD"`
	Profiles                  string   `xml:"profiles,attr"`
	Type                      string   `xml:"type,attr"`
	MinBufferTime             string   `xml:"minBufferTime,attr"`
	MediaPresentationDuration string   `xml:"mediaPresentationDuration,attr"`
	Period                    Period   `xml:"Period"`
}

type Period struct {
	ID            string        `xml:"id,attr"`
	AdaptationSet AdaptationSet `xml:"AdaptationSet"`
}

type AdaptationSet struct {
	ID               string         `xml:"id,attr"`
	ContentType      string         `xml:"contentType,attr"`
	MIMEType         string         `xml:"mimeType,attr"`
	SegmentAlignment bool           `xml:"segmentAlignment,attr"`
	Representation   Representation `xml:"Representation"`
}

type Representation struct {
	ID                string          `xml:"id,attr"`
	Codecs            string          `xml:"codecs,attr"`
	Bandwidth         int             `xml:"bandwidth,attr"`
	AudioSamplingRate int             `xml:"audioSamplingRate,attr"`
	SegmentTemplate   SegmentTemplate `xml:"SegmentTemplate"`
}

type SegmentTemplate struct {
	Timescale       int             `xml:"timescale,attr"`
	Initialization  string          `xml:"initialization,attr"`
	Media           string          `xml:"media,attr"`
	StartNumber     int             `xml:"startNumber,attr"`
	SegmentTimeline SegmentTimeline `xml:"SegmentTimeline"`
}

type SegmentTimeline struct {
	Segments []Segment `xml:"S"`
}

type Segment struct {
	Duration int `xml:"d,attr"`
	Repeat   int `xml:"r,attr,omitempty"`
}

type StreamInfo struct {
	Codec      string
	MIMEType   string
	SampleRate int
	Parts      Parts
}

type Parts struct {
	InitializationURLTemplate string
	Count                     int
}

func (m *MPD) parts() (*Parts, error) {
	contentType := m.Period.AdaptationSet.ContentType
	mimeType := m.Period.AdaptationSet.MIMEType
	if contentType != "audio" && !strings.HasPrefix(mimeType, "audio/") {
		return nil, fmt.Errorf("unexpected content type %q with mime type %q", contentType, mimeType)
	}

	const maxParts = 4096
	partsCount := 1 // Include the initialization segment.
	for _, segment := range m.Period.AdaptationSet.Representation.SegmentTemplate.SegmentTimeline.Segments {
		if segment.Repeat < 0 || segment.Repeat >= maxParts-partsCount {
			return nil, fmt.Errorf("unsupported segment repeat count: %d", segment.Repeat)
		}
		partsCount += segment.Repeat + 1
	}

	return &Parts{
		InitializationURLTemplate: m.Period.AdaptationSet.Representation.SegmentTemplate.Media,
		Count:                     partsCount,
	}, nil
}

func ParseStreamInfo(r io.Reader) (*StreamInfo, error) {
	var mpd MPD
	dec := xml.NewDecoder(r)
	dec.Strict = true
	if err := dec.Decode(&mpd); nil != err {
		return nil, fmt.Errorf("parse mpd: %v", err)
	}

	parts, err := mpd.parts()
	if nil != err {
		return nil, fmt.Errorf("get parts: %v", err)
	}

	return &StreamInfo{
		Codec:      mpd.Period.AdaptationSet.Representation.Codecs,
		MIMEType:   mpd.Period.AdaptationSet.MIMEType,
		SampleRate: mpd.Period.AdaptationSet.Representation.AudioSamplingRate,
		Parts:      *parts,
	}, nil
}
