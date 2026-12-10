// Package nemc 는 응급의료기관 공공데이터를 조회한다.
package nemc

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/goldenroute/state/internal/stream"
)

const baseURL = "https://apis.data.go.kr/B552657/ErmctInfoInqireService/"
const pageSize = 100

type Client struct {
	key  string
	http *http.Client
	log  *slog.Logger
}

func NewClient(key string, log *slog.Logger) *Client {
	key = strings.TrimSpace(key)
	if strings.Contains(key, "%") {
		if decoded, err := url.QueryUnescape(key); err == nil {
			key = decoded
		}
	}
	return &Client{
		key: key,
		http: &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}},
		log: log,
	}
}

type item struct {
	ID    string `xml:"hpid"`
	Name  string `xml:"dutyName"`
	Lat   string `xml:"wgs84Lat"`
	Lng   string `xml:"wgs84Lon"`
	Beds  string `xml:"hvec"`
	CT    string `xml:"hvctayn"`
	MRI   string `xml:"hvmriayn"`
	Angio string `xml:"hvangioayn"`
	ECMO  string `xml:"hvecmoayn"`
	Venti string `xml:"hvventiayn"`
}

type response struct {
	XMLName xml.Name `xml:"response"`
	Code    string   `xml:"header>resultCode"`
	Total   *int     `xml:"body>totalCount"`
	Items   []item   `xml:"body>items>item"`
}

type Hospital struct {
	Name     string
	Lat, Lng float64
}

// Hospitals 는 서울 기관의 좌표를 조회한다.
func (c *Client) Hospitals(ctx context.Context) (map[string]Hospital, error) {
	items, err := c.pages(ctx, "getEgytListInfoInqire", "Q0")
	if err != nil {
		return nil, err
	}
	hospitals := make(map[string]Hospital, len(items))
	for _, v := range items {
		lat, e1 := strconv.ParseFloat(strings.TrimSpace(v.Lat), 64)
		lng, e2 := strconv.ParseFloat(strings.TrimSpace(v.Lng), 64)
		id := strings.TrimSpace(v.ID)
		if id == "" || strings.TrimSpace(v.Name) == "" || e1 != nil || e2 != nil || !(lat >= -90 && lat <= 90 && lng >= -180 && lng <= 180) || lat == 0 || lng == 0 {
			c.log.Warn("기본정보 누락", "hospitalId", id)
			continue
		}
		hospitals[id] = Hospital{Name: strings.TrimSpace(v.Name), Lat: lat, Lng: lng}
	}
	if len(hospitals) == 0 {
		return nil, fmt.Errorf("유효한 기관 기본정보 없음")
	}
	return hospitals, nil
}

// Statuses 는 조회한 가용 병상과 시작 시 읽은 기본정보를 기관코드로 결합한다.
func (c *Client) Statuses(ctx context.Context, hospitals map[string]Hospital) ([]stream.HospitalStatus, error) {
	items, err := c.pages(ctx, "getEmrrmRltmUsefulSckbdInfoInqire", "STAGE1")
	if err != nil {
		return nil, err
	}
	statuses := make([]stream.HospitalStatus, 0, len(items))
	now := time.Now().UnixMilli()
	for _, v := range items {
		id := strings.TrimSpace(v.ID)
		h, ok := hospitals[id]
		beds, err := strconv.Atoi(strings.TrimSpace(v.Beds))
		if !ok || err != nil {
			c.log.Warn("가용병상 또는 기본정보 누락", "hospitalId", id)
			continue
		}
		if beds < 0 {
			c.log.Warn("응급실 과밀", "hospitalId", id, "beds", beds)
			beds = 0
		}
		avail := beds
		s := stream.HospitalStatus{HospitalID: id, Name: h.Name, Lat: h.Lat, Lng: h.Lng, AvailableBeds: &avail, At: now}
		for _, cap := range []struct{ value, name string }{
			{v.CT, "CT"}, {v.MRI, "MRI"}, {v.Angio, "ANGIOGRAPHY"}, {v.ECMO, "ECMO"}, {v.Venti, "VENTILATOR"},
		} {
			if strings.EqualFold(strings.TrimSpace(cap.value), "Y") {
				s.Capabilities = append(s.Capabilities, cap.name)
			}
		}
		statuses = append(statuses, s)
	}
	if len(statuses) == 0 {
		return nil, fmt.Errorf("유효한 가용병상 정보 없음")
	}
	return statuses, nil
}

func (c *Client) pages(ctx context.Context, operation, regionKey string) ([]item, error) {
	var all []item
	for page := 1; ; page++ {
		u, _ := url.Parse(baseURL + operation)
		q := u.Query()
		q.Set("serviceKey", c.key)
		q.Set(regionKey, "서울특별시")
		q.Set("pageNo", strconv.Itoa(page))
		q.Set("numOfRows", strconv.Itoa(pageSize))
		u.RawQuery = q.Encode()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, fmt.Errorf("요청 생성 실패")
		}
		res, err := c.http.Do(req)
		if err != nil {
			// HTTP 오류에는 인증키가 들어간 URL 이 포함될 수 있다.
			return nil, fmt.Errorf("공공데이터 요청 실패")
		}
		if res.StatusCode != http.StatusOK {
			res.Body.Close()
			return nil, fmt.Errorf("공공데이터 HTTP 상태 %d", res.StatusCode)
		}
		var data response
		err = xml.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&data)
		res.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("공공데이터 XML 파싱 실패: %w", err)
		}
		if data.Code != "00" && data.Code != "0" {
			return nil, fmt.Errorf("공공데이터 응답 오류")
		}
		if data.Total == nil || *data.Total <= 0 || *data.Total > 10000 || len(data.Items) == 0 || len(all)+len(data.Items) > *data.Total {
			return nil, fmt.Errorf("공공데이터 응답이 비었거나 불완전함")
		}
		all = append(all, data.Items...)
		if len(all) == *data.Total {
			return all, nil
		}
	}
}
