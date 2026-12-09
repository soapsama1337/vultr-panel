package aws

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
)

// signV4 按 AWS SigV4 规范对请求签名：设置 X-Amz-Date、X-Amz-Content-Sha256 与 Authorization 头。
// service/region 为空时回退到凭证中的 Service/Region（经 RegionOr/ServiceOr 取默认值）。
func signV4(req *http.Request, cred Credential, service, region string, payload []byte) {
	if strings.TrimSpace(service) == "" {
		service = cred.ServiceOr()
	} else {
		service = strings.TrimSpace(service)
	}
	if strings.TrimSpace(region) == "" {
		region = cred.RegionOr()
	} else {
		region = strings.TrimSpace(region)
	}

	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")

	payloadHashBytes := sha256.Sum256(payload)
	payloadHash := hex.EncodeToString(payloadHashBytes[:])

	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)

	host := req.Host
	if host == "" && req.URL != nil {
		host = req.URL.Host
	}
	host = strings.TrimSpace(host)

	// canonical headers 须按头名排序：host、x-amz-content-sha256、x-amz-date 已按字母序排列。
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonicalHeaders := "host:" + host + "\n" +
		"x-amz-content-sha256:" + payloadHash + "\n" +
		"x-amz-date:" + amzDate + "\n"

	canonicalURI := "/"
	canonicalQuery := ""
	if req.URL != nil {
		canonicalURI = awsSigV4CanonicalURI(req.URL.EscapedPath())
		canonicalQuery = awsSigV4CanonicalQuery(req.URL.Query())
	}

	method := req.Method
	if method == "" {
		method = http.MethodGet
	}

	canonicalRequest := strings.Join([]string{
		method,
		canonicalURI,
		canonicalQuery,
		canonicalHeaders,
		signedHeaders,
		payloadHash,
	}, "\n")

	scope := dateStamp + "/" + region + "/" + service + "/aws4_request"
	canonicalHashBytes := sha256.Sum256([]byte(canonicalRequest))
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		scope,
		hex.EncodeToString(canonicalHashBytes[:]),
	}, "\n")

	kDate := awsSigV4HMACSHA256([]byte("AWS4"+cred.SK), dateStamp)
	kRegion := awsSigV4HMACSHA256(kDate, region)
	kService := awsSigV4HMACSHA256(kRegion, service)
	kSigning := awsSigV4HMACSHA256(kService, "aws4_request")
	signatureBytes := awsSigV4HMACSHA256(kSigning, stringToSign)
	signature := hex.EncodeToString(signatureBytes)

	authorization := fmt.Sprintf(
		"AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		cred.AK, scope, signedHeaders, signature,
	)
	req.Header.Set("Authorization", authorization)
}

// awsSigV4HMACSHA256 计算 HMAC-SHA256。
func awsSigV4HMACSHA256(key []byte, data string) []byte {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(data))
	return mac.Sum(nil)
}

// awsSigV4CanonicalURI 规范化 canonical URI：空路径归一为 "/"，各路径段按 RFC 3986 编码。
func awsSigV4CanonicalURI(escapedPath string) string {
	if escapedPath == "" {
		return "/"
	}
	segments := strings.Split(escapedPath, "/")
	for i, segment := range segments {
		segments[i] = awsSigV4URIEncode(awsSigV4PercentDecode(segment))
	}
	uri := strings.Join(segments, "/")
	if uri == "" {
		return "/"
	}
	if !strings.HasPrefix(uri, "/") {
		uri = "/" + uri
	}
	return uri
}

// awsSigV4CanonicalQuery 规范化 canonical query：键值按 RFC 3986 编码，并按编码后的键、值排序后拼接。
func awsSigV4CanonicalQuery(query map[string][]string) string {
	type pair struct {
		key   string
		value string
	}
	pairs := make([]pair, 0, len(query))
	for key, values := range query {
		encodedKey := awsSigV4URIEncode(key)
		if len(values) == 0 {
			pairs = append(pairs, pair{key: encodedKey})
			continue
		}
		for _, value := range values {
			pairs = append(pairs, pair{key: encodedKey, value: awsSigV4URIEncode(value)})
		}
	}
	sort.Slice(pairs, func(i, j int) bool {
		if pairs[i].key != pairs[j].key {
			return pairs[i].key < pairs[j].key
		}
		return pairs[i].value < pairs[j].value
	})
	parts := make([]string, len(pairs))
	for i, p := range pairs {
		parts[i] = p.key + "=" + p.value
	}
	return strings.Join(parts, "&")
}

// awsSigV4URIEncode 按 SigV4 规则进行 URI 编码：非保留字符 A-Za-z0-9-_.~ 不编码，其余编码为 %XX。
func awsSigV4URIEncode(s string) string {
	var builder strings.Builder
	builder.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == '~' {
			builder.WriteByte(c)
			continue
		}
		fmt.Fprintf(&builder, "%%%02X", c)
	}
	return builder.String()
}

// awsSigV4PercentDecode 解码 %XX 转义，非法转义原样保留。
func awsSigV4PercentDecode(s string) string {
	var builder strings.Builder
	builder.Grow(len(s))
	for i := 0; i < len(s); {
		if s[i] == '%' && i+2 < len(s) {
			if value, err := awsSigV4ParseHexByte(s[i+1 : i+3]); err == nil {
				builder.WriteByte(value)
				i += 3
				continue
			}
		}
		builder.WriteByte(s[i])
		i++
	}
	return builder.String()
}

func awsSigV4ParseHexByte(s string) (byte, error) {
	var value byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		value <<= 4
		switch {
		case c >= '0' && c <= '9':
			value |= c - '0'
		case c >= 'a' && c <= 'f':
			value |= c - 'a' + 10
		case c >= 'A' && c <= 'F':
			value |= c - 'A' + 10
		default:
			return 0, fmt.Errorf("非法十六进制字符 %q", c)
		}
	}
	return value, nil
}

// endpointFor 返回某服务的 API 基地址（不带末尾路径）。
// baseOverride 非空时返回 TrimRight(baseOverride,"/")+"/"+service（测试 mock 用）；
// billing 固定走 us-east-1（忽略 region）；其余服务按 region 拼接，region 空用 us-east-1。
func endpointFor(baseOverride, service, region string) string {
	if strings.TrimSpace(baseOverride) != "" {
		return strings.TrimRight(baseOverride, "/") + "/" + service
	}
	if service == "billing" {
		return "https://billing.us-east-1.amazonaws.com"
	}
	if strings.TrimSpace(region) == "" {
		region = "us-east-1"
	}
	return "https://" + service + "." + region + ".amazonaws.com"
}

// AWSError 是解析后的 AWS API 错误。
type AWSError struct {
	StatusCode int
	Code       string
	Message    string
	Service    string
}

// Error 返回可读的中文错误信息。
// 值接收者：这样 AWSError 值与 *AWSError 都实现 error，
// module.IsAuthError 对两种形态做 errors.As 探测都不会 panic。
func (e AWSError) Error() string {
	parts := []string{"AWS 请求失败"}
	if strings.TrimSpace(e.Service) != "" {
		parts = append(parts, "服务 "+e.Service)
	}
	if e.StatusCode != 0 {
		parts = append(parts, fmt.Sprintf("状态码 %d", e.StatusCode))
	}
	if strings.TrimSpace(e.Code) != "" {
		parts = append(parts, "错误码 "+e.Code)
	}
	if strings.TrimSpace(e.Message) != "" {
		parts = append(parts, e.Message)
	} else {
		parts = append(parts, "未知错误")
	}
	return strings.Join(parts, "，")
}

// parseAWSError 解析 AWS 错误响应：支持 JSON（__type/message、message、Code/Message）
// 与 XML（ErrorResponse/Error 根元素或 Response/Errors/Error 嵌套形态，内含 Code/Message）两种格式；解析失败时回退到截断后的响应体文本。
func parseAWSError(service string, status int, body []byte) error {
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		message := http.StatusText(status)
		if message == "" {
			message = "未知错误"
		}
		return &AWSError{StatusCode: status, Service: service, Message: message}
	}

	if strings.HasPrefix(trimmed, "{") {
		if awsErr, ok := parseAWSJSONError(service, status, []byte(trimmed)); ok {
			return awsErr
		}
	}
	if strings.HasPrefix(trimmed, "<") {
		if awsErr, ok := parseAWSXMLError(service, status, []byte(trimmed)); ok {
			return awsErr
		}
	}

	return &AWSError{
		StatusCode: status,
		Service:    service,
		Message:    truncateAWSErrorText(trimmed, 512),
	}
}

func parseAWSJSONError(service string, status int, body []byte) (error, bool) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, false
	}
	lookup := func(keys ...string) string {
		for _, want := range keys {
			for key, value := range raw {
				if strings.EqualFold(key, want) {
					var text string
					if err := json.Unmarshal(value, &text); err == nil {
						return strings.TrimSpace(text)
					}
					return strings.Trim(strings.TrimSpace(string(value)), "\"")
				}
			}
		}
		return ""
	}
	code := lookup("__type", "code")
	message := lookup("message")
	if code == "" && message == "" {
		return nil, false
	}
	if message == "" {
		message = truncateAWSErrorText(strings.TrimSpace(string(body)), 512)
	}
	return &AWSError{StatusCode: status, Code: code, Message: message, Service: service}, true
}

func parseAWSXMLError(service string, status int, body []byte) (error, bool) {
	var wrapped struct {
		XMLName xml.Name `xml:"ErrorResponse"`
		Error   struct {
			Code    string `xml:"Code"`
			Message string `xml:"Message"`
		} `xml:"Error"`
	}
	if err := xml.Unmarshal(body, &wrapped); err == nil &&
		(strings.TrimSpace(wrapped.Error.Code) != "" || strings.TrimSpace(wrapped.Error.Message) != "") {
		return &AWSError{
			StatusCode: status,
			Code:       strings.TrimSpace(wrapped.Error.Code),
			Message:    strings.TrimSpace(wrapped.Error.Message),
			Service:    service,
		}, true
	}

	var direct struct {
		XMLName xml.Name `xml:"Error"`
		Code    string   `xml:"Code"`
		Message string   `xml:"Message"`
	}
	if err := xml.Unmarshal(body, &direct); err == nil &&
		(strings.TrimSpace(direct.Code) != "" || strings.TrimSpace(direct.Message) != "") {
		return &AWSError{
			StatusCode: status,
			Code:       strings.TrimSpace(direct.Code),
			Message:    strings.TrimSpace(direct.Message),
			Service:    service,
		}, true
	}
	// 兜底：EC2 实际报错为 Response/Errors/Error 嵌套形态，用词元扫描按路径提取 Code/Message。
	if awsErr, ok := parseAWSXMLErrorNested(service, status, body); ok {
		return awsErr, true
	}
	return nil, false
}

// parseAWSXMLErrorNested 扫描 XML 中 Error 元素下的 Code/Message（任意嵌套层级，首个为准）。
func parseAWSXMLErrorNested(service string, status int, body []byte) (error, bool) {
	decoder := xml.NewDecoder(strings.NewReader(string(body)))
	var stack []string
	var code, message string
	for {
		token, err := decoder.Token()
		if err != nil {
			break
		}
		switch t := token.(type) {
		case xml.StartElement:
			stack = append(stack, t.Name.Local)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) < 2 || !strings.EqualFold(stack[len(stack)-2], "Error") {
				continue
			}
			text := strings.TrimSpace(string(t))
			if text == "" {
				continue
			}
			switch {
			case strings.EqualFold(stack[len(stack)-1], "Code") && code == "":
				code = text
			case strings.EqualFold(stack[len(stack)-1], "Message") && message == "":
				message = text
			}
		}
	}
	if code == "" && message == "" {
		return nil, false
	}
	return &AWSError{StatusCode: status, Code: code, Message: message, Service: service}, true
}

func truncateAWSErrorText(text string, maxRunes int) string {
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	return string(runes[:maxRunes])
}
