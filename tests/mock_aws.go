package tests

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MockAWS 是本地 AWS API 模拟器（离线端到端测试用，与 tests 包内其他 mock 同约定）：
// 按 Access Key 的 Credential 隔离账号空间；AK 非空才放行，AK 含 BAD → 403（与其他 mock 约定一致）。
// 路由前缀：/ec2（Query 协议 XML）、/lightsail、/ssm、/billing（JSON）、/sts（XML）。
type MockAWS struct {
	mu      sync.Mutex
	spaces  map[string]*awsSpace
	seq     int
	baseURL string
	srv     *http.Server
}

type awsSpace struct {
	ec2       map[string]*awsEC2Instance
	ec2Order  []string
	lightsail map[string]*awsLSInstance
	lsOrder   []string
	redeemed  bool
	credits   []map[string]any
	sgCreated bool
}

type awsEC2Instance struct {
	ID            string
	ImageID       string
	InstanceType  string
	KeyName       string
	Name          string
	UserData      string
	State         string // 期望状态：running / stopped
	PublicIP      string
	PrivateIP     string
	DescribeCount int
	LaunchTime    string
}

type awsLSInstance struct {
	Name         string
	BlueprintID  string
	BundleID     string
	State        string
	PublicIP     string
	PrivateIP    string
	AZ           string
	CreatedAt    int64
	CPUCount     int
	RAMSizeInGb  float64
	DiskSizeInGb int
}

func NewMockAWS() *MockAWS {
	return &MockAWS{spaces: map[string]*awsSpace{}}
}

func (m *MockAWS) Start() string {
	mux := http.NewServeMux()
	mux.HandleFunc("/", m.handle)
	m.srv = &http.Server{Handler: mux}
	ln, err := netListen("127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	m.baseURL = "http://" + ln.Addr().String()
	go m.srv.Serve(ln)
	return m.baseURL
}

func (m *MockAWS) Close() {
	if m.srv != nil {
		m.srv.Close()
	}
}

func (m *MockAWS) spaceForLocked(ak string) *awsSpace {
	sp, ok := m.spaces[ak]
	if !ok {
		sp = &awsSpace{
			ec2:       map[string]*awsEC2Instance{},
			lightsail: map[string]*awsLSInstance{},
		}
		m.spaces[ak] = sp
	}
	return sp
}

// awsAK 从 Authorization 头的 Credential scope 中提取 Access Key id。
func awsAK(auth string) string {
	if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=") {
		return ""
	}
	rest := strings.TrimPrefix(auth, "AWS4-HMAC-SHA256 Credential=")
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		rest = rest[:i]
	}
	return strings.TrimSpace(rest)
}

func (m *MockAWS) handle(w http.ResponseWriter, r *http.Request) {
	bodyBytes, _ := io.ReadAll(r.Body)
	path := r.URL.Path

	service := awsServiceOf(path, r)
	ak := awsAK(r.Header.Get("Authorization"))
	upperAK := strings.ToUpper(ak)
	valid := ak != "" && !strings.Contains(upperAK, "BAD")
	if !valid {
		if service == "ec2" || service == "sts" {
			writeAWSXML(w, 403, `<Response><Errors><Error><Code>AccessDenied</Code><Message>Forbidden</Message></Error></Errors><RequestID>mock-request</RequestID></Response>`)
		} else {
			writeJSON2(w, 403, map[string]string{"message": "Forbidden"})
		}
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	sp := m.spaceForLocked(ak)

	switch service {
	case "ec2":
		m.handleEC2(w, r, sp, awsFormValues(r, bodyBytes))
	case "lightsail":
		m.handleLightsail(w, r, sp, bodyBytes)
	case "ssm":
		m.handleSSM(w, r, sp, bodyBytes)
	case "sts":
		writeAWSXML(w, 200, `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><Account>123456789012</Account><Arn>arn:aws:iam::123456789012:user/mock</Arn><UserId>AIDAMOCK</UserId><GetCallerIdentityResult><Account>123456789012</Account><Arn>arn:aws:iam::123456789012:user/mock</Arn><UserId>AIDAMOCK</UserId></GetCallerIdentityResult><ResponseMetadata><RequestId>mock-request</RequestId></ResponseMetadata></GetCallerIdentityResponse>`)
	case "billing":
		m.handleBilling(w, r, sp, ak, bodyBytes)
	default:
		writeJSON2(w, 404, map[string]string{"message": "not found: " + path})
	}
}

func awsServiceOf(path string, r *http.Request) string {
	for _, svc := range []string{"ec2", "lightsail", "ssm", "sts", "billing"} {
		if path == "/"+svc || strings.HasPrefix(path, "/"+svc+"/") {
			return svc
		}
	}
	// 根路径兜底：按目标头/表单 Action 分发。
	target := r.Header.Get("X-Amz-Target")
	switch {
	case strings.Contains(target, "Lightsail"):
		return "lightsail"
	case strings.Contains(target, "AmazonSSM"):
		return "ssm"
	case strings.Contains(target, "Billing"):
		return "billing"
	}
	return "unknown"
}

func awsFormValues(r *http.Request, bodyBytes []byte) url.Values {
	vals := url.Values{}
	for k, vs := range r.URL.Query() {
		vals[k] = append(vals[k], vs...)
	}
	if parsed, err := url.ParseQuery(string(bodyBytes)); err == nil {
		for k, vs := range parsed {
			vals[k] = vs
		}
	}
	return vals
}

func writeAWSXML(w http.ResponseWriter, code int, body string) {
	w.Header().Set("Content-Type", "application/xml")
	w.WriteHeader(code)
	io.WriteString(w, body)
}

func awsEscape(s string) string {
	var b strings.Builder
	_ = xml.EscapeText(&b, []byte(s))
	return b.String()
}

func awsActionOf(target string) string {
	if i := strings.LastIndexByte(target, '.'); i >= 0 {
		return target[i+1:]
	}
	return target
}

func awsJSONString(bodyBytes []byte) map[string]any {
	var b map[string]any
	if len(bodyBytes) > 0 {
		_ = json.Unmarshal(bodyBytes, &b)
	}
	if b == nil {
		b = map[string]any{}
	}
	return b
}

func awsStrField(b map[string]any, key string) string {
	if v, ok := b[key].(string); ok {
		return v
	}
	// 大小写不敏感兜底（如 Name / name）。
	for k, v := range b {
		if strings.EqualFold(k, key) {
			if s, ok := v.(string); ok {
				return s
			}
		}
	}
	return ""
}

func awsStrSliceField(b map[string]any, key string) []string {
	raw, ok := b[key].([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(raw))
	for _, v := range raw {
		if s, ok := v.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// ---------------- EC2（Query 协议，XML） ----------------

const awsEC2NS = `xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"`

func (m *MockAWS) handleEC2(w http.ResponseWriter, r *http.Request, sp *awsSpace, vals url.Values) {
	action := vals.Get("Action")
	switch action {
	case "DescribeRegions":
		item := func(name, endpoint string) string {
			return "<item><regionName>" + name + "</regionName><name>" + name + "</name><regionEndpoint>" + endpoint + "</regionEndpoint><endpoint>" + endpoint + "</endpoint><optInStatus>opt-in-not-required</optInStatus></item>"
		}
		items := item("us-east-1", "ec2.us-east-1.amazonaws.com") + item("eu-west-1", "ec2.eu-west-1.amazonaws.com")
		writeAWSXML(w, 200, "<DescribeRegionsResponse "+awsEC2NS+"><requestId>mock-request</requestId><regionInfo>"+items+"</regionInfo></DescribeRegionsResponse>")
	case "DescribeInstances":
		ids := awsInstanceIDsFromVals(vals, true)
		var sb strings.Builder
		sb.WriteString("<DescribeInstancesResponse " + awsEC2NS + "><requestId>mock-request</requestId>")
		var inner strings.Builder
		for _, id := range sp.ec2Order {
			inst, ok := sp.ec2[id]
			if !ok {
				continue
			}
			if len(ids) > 0 && !awsContainsString(ids, id) {
				continue
			}
			state, pub := inst.describeState()
			inner.WriteString(awsEC2InstanceXML(inst, state, pub))
		}
		instances := inner.String()
		sb.WriteString("<reservationSet><item><reservationId>r-mock</reservationId><ownerId>123456789012</ownerId><groupSet/><instancesSet>" + instances + "</instancesSet></item></reservationSet>")
		sb.WriteString("<reservations><reservation><reservationId>r-mock</reservationId><ownerId>123456789012</ownerId><instances>" + instances + "</instances></reservation></reservations>")
		sb.WriteString("</DescribeInstancesResponse>")
		writeAWSXML(w, 200, sb.String())
	case "RunInstances":
		m.seq++
		seq := m.seq
		imageID := vals.Get("ImageId")
		if imageID == "" {
			imageID = "ami-0mock1234"
		}
		itype := vals.Get("InstanceType")
		if itype == "" {
			itype = "t3.micro"
		}
		name := awsNameTagFromVals(vals)
		id := fmt.Sprintf("i-mock%04d", seq)
		if name == "" {
			name = id
		}
		inst := &awsEC2Instance{
			ID:           id,
			ImageID:      imageID,
			InstanceType: itype,
			KeyName:      vals.Get("KeyName"),
			Name:         name,
			UserData:     vals.Get("UserData"),
			State:        "running",
			PublicIP:     "192.0.2." + itoa(10+seq%200),
			PrivateIP:    "10.0.0." + itoa(10+seq%200),
			LaunchTime:   time.Now().UTC().Format(time.RFC3339),
		}
		sp.ec2[id] = inst
		sp.ec2Order = append(sp.ec2Order, id)
		writeAWSXML(w, 200, "<RunInstancesResponse "+awsEC2NS+"><requestId>mock-request</requestId><instancesSet>"+awsEC2InstanceXML(inst, "pending", inst.PublicIP)+"</instancesSet></RunInstancesResponse>")
	case "StartInstances", "RebootInstances":
		for _, id := range awsInstanceIDsFromVals(vals, false) {
			if inst, ok := sp.ec2[id]; ok {
				inst.State = "running"
			}
		}
		writeAWSXML(w, 200, "<"+action+"Response "+awsEC2NS+"><requestId>mock-request</requestId></"+action+"Response>")
	case "StopInstances":
		for _, id := range awsInstanceIDsFromVals(vals, false) {
			if inst, ok := sp.ec2[id]; ok {
				inst.State = "stopped"
			}
		}
		writeAWSXML(w, 200, "<StopInstancesResponse "+awsEC2NS+"><requestId>mock-request</requestId></StopInstancesResponse>")
	case "TerminateInstances":
		var items strings.Builder
		for _, id := range awsInstanceIDsFromVals(vals, false) {
			if _, ok := sp.ec2[id]; ok {
				delete(sp.ec2, id)
				items.WriteString("<item><instanceId>" + awsEscape(id) + "</instanceId><currentState><code>48</code><name>terminated</name></currentState><previousState><code>16</code><name>running</name></previousState></item>")
			}
		}
		writeAWSXML(w, 200, "<TerminateInstancesResponse "+awsEC2NS+"><requestId>mock-request</requestId><terminatedInstances>"+items.String()+"</terminatedInstances></TerminateInstancesResponse>")
	case "DescribeVpcs":
		item := "<item><vpcId>vpc-default</vpcId><state>available</state><cidrBlock>172.31.0.0/16</cidrBlock><isDefault>true</isDefault><dhcpOptionsId>dopt-mock</dhcpOptionsId></item>"
		writeAWSXML(w, 200, "<DescribeVpcsResponse "+awsEC2NS+"><requestId>mock-request</requestId><vpcSet>"+item+"</vpcSet><vpcs>"+item+"</vpcs></DescribeVpcsResponse>")
	case "DescribeSecurityGroups":
		// sgCreated 置位前安全组不存在：返回空列表，让后端走 Create/Authorize 路径。
		item := ""
		if sp.sgCreated {
			item = awsSGItemXML()
		}
		writeAWSXML(w, 200, "<DescribeSecurityGroupsResponse "+awsEC2NS+"><requestId>mock-request</requestId><securityGroupInfo>"+item+"</securityGroupInfo><securityGroups>"+item+"</securityGroups></DescribeSecurityGroupsResponse>")
	case "CreateSecurityGroup":
		sp.sgCreated = true
		writeAWSXML(w, 200, "<CreateSecurityGroupResponse "+awsEC2NS+"><requestId>mock-request</requestId><groupId>sg-mockallowall</groupId><GroupId>sg-mockallowall</GroupId><return>true</return></CreateSecurityGroupResponse>")
	case "AuthorizeSecurityGroupIngress":
		sp.sgCreated = true
		writeAWSXML(w, 200, "<AuthorizeSecurityGroupIngressResponse "+awsEC2NS+"><requestId>mock-request</requestId><return>true</return></AuthorizeSecurityGroupIngressResponse>")
	case "DescribeKeyPairs":
		item := "<item><keyName>mock-key</keyName><keyFingerprint>mock-fingerprint</keyFingerprint><keyPairId>key-mock</keyPairId></item>"
		writeAWSXML(w, 200, "<DescribeKeyPairsResponse "+awsEC2NS+"><requestId>mock-request</requestId><keySet>"+item+"</keySet></DescribeKeyPairsResponse>")
	case "DescribeImages":
		item := "<item><imageId>ami-0mock1234</imageId><imageLocation>mock</imageLocation><state>available</state><imageType>machine</imageType><architecture>x86_64</architecture><name>mock-image</name></item>"
		writeAWSXML(w, 200, "<DescribeImagesResponse "+awsEC2NS+"><requestId>mock-request</requestId><imagesSet>"+item+"</imagesSet><imageSet>"+item+"</imageSet></DescribeImagesResponse>")
	default:
		writeAWSXML(w, 400, "<Response><Errors><Error><Code>InvalidAction</Code><Message>Unknown action: "+awsEscape(action)+"</Message></Error></Errors><RequestID>mock-request</RequestID></Response>")
	}
}

func awsSGItemXML() string {
	perm := "<item><ipProtocol>-1</ipProtocol><fromPort>-1</fromPort><toPort>-1</toPort><userIdGroupPairs><item><userId>123456789012</userId><groupId>sg-mockallowall</groupId></item></userIdGroupPairs><ipRanges><item><cidrIp>0.0.0.0/0</cidrIp></item></ipRanges><ipv6Ranges/><prefixListIds/></item>"
	return "<item><ownerId>123456789012</ownerId><groupName>vultr-panel-allow-all</groupName><groupId>sg-mockallowall</groupId><description>mock allow all</description><ipPermissions>" + perm + "</ipPermissions><ipPermissionsEgress>" + perm + "</ipPermissionsEgress></item>"
}

func awsContainsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// awsInstanceIDsFromVals 收集 InstanceId.1..N；includeFilter 时也识别 Filter 中 Name=instance-id 的值。
func awsInstanceIDsFromVals(vals url.Values, includeFilter bool) []string {
	var ids []string
	for i := 1; ; i++ {
		v := vals.Get("InstanceId." + strconv.Itoa(i))
		if v == "" {
			break
		}
		ids = append(ids, v)
	}
	if includeFilter && len(ids) == 0 {
		for i := 1; ; i++ {
			name := vals.Get("Filter." + strconv.Itoa(i) + ".Name")
			if name == "" {
				break
			}
			if name != "instance-id" {
				continue
			}
			for j := 1; ; j++ {
				v := vals.Get("Filter." + strconv.Itoa(i) + ".Value." + strconv.Itoa(j))
				if v == "" {
					break
				}
				ids = append(ids, v)
			}
		}
	}
	return ids
}

// awsNameTagFromVals 从 TagSpecification 中取 Name 标签值。
// 真实 EC2 协议为单数命名 TagSpecification.N.Tag.M.Key/Value（键名匹配 TagSpecification.*.Tag.*.Key）；
// 同时兼容旧后端误写的复数 .Tags. 形式，以便后端提交先后任意顺序都可用。
func awsNameTagFromVals(vals url.Values) string {
	for k, vs := range vals {
		if !strings.HasPrefix(k, "TagSpecification") || !strings.HasSuffix(k, ".Key") ||
			!(strings.Contains(k, ".Tag.") || strings.Contains(k, ".Tags.")) || len(vs) == 0 {
			continue
		}
		if strings.EqualFold(vs[0], "Name") {
			return vals.Get(strings.TrimSuffix(k, "Key") + "Value")
		}
	}
	return ""
}

// describeState 返回本次 DescribeInstances 应呈现的状态与公网 IP：
// 首次描述为 pending 且无公网 IP，之后期望状态为 running 时为 running 并带公网 IP。
func (inst *awsEC2Instance) describeState() (stateName, publicIP string) {
	inst.DescribeCount++
	if inst.State == "stopped" {
		return "stopped", ""
	}
	if inst.DescribeCount == 1 {
		return "pending", ""
	}
	return "running", inst.PublicIP
}

func awsEC2InstanceXML(inst *awsEC2Instance, stateName, publicIP string) string {
	code := map[string]int{"pending": 0, "running": 16, "stopped": 80, "terminated": 48}[stateName]
	pubAssoc := ""
	if publicIP != "" {
		pubAssoc = "<publicIp>" + awsEscape(publicIP) + "</publicIp><publicIpAddress>" + awsEscape(publicIP) + "</publicIpAddress>"
	}
	tagSet := "<tagSet><item><key>Name</key><value>" + awsEscape(inst.Name) + "</value></item><tag><key>Name</key><value>" + awsEscape(inst.Name) + "</value></tag></tagSet>"
	return "<item>" +
		"<instanceId>" + awsEscape(inst.ID) + "</instanceId>" +
		"<imageId>" + awsEscape(inst.ImageID) + "</imageId>" +
		"<instanceType>" + awsEscape(inst.InstanceType) + "</instanceType>" +
		"<state><code>" + strconv.Itoa(code) + "</code><name>" + stateName + "</name></state>" +
		"<launchTime>" + awsEscape(inst.LaunchTime) + "</launchTime>" +
		"<keyName>" + awsEscape(inst.KeyName) + "</keyName>" +
		"<vpcId>vpc-default</vpcId>" +
		"<privateIpAddress>" + awsEscape(inst.PrivateIP) + "</privateIpAddress>" +
		"<userData>" + awsEscape(inst.UserData) + "</userData>" +
		pubAssoc +
		"<networkInterfaceSet><item>" +
		"<networkInterfaceId>eni-mock</networkInterfaceId>" +
		"<privateIpAddress>" + awsEscape(inst.PrivateIP) + "</privateIpAddress>" +
		"<association>" + pubAssoc + "<ipOwnerId>123456789012</ipOwnerId></association>" +
		"<groupSet><item><groupId>sg-mockallowall</groupId><groupName>vultr-panel-allow-all</groupName></item></groupSet>" +
		"</item></networkInterfaceSet>" +
		tagSet +
		"</item>"
}

// ---------------- Lightsail（JSON，X-Amz-Target 分发） ----------------

func (m *MockAWS) handleLightsail(w http.ResponseWriter, r *http.Request, sp *awsSpace, bodyBytes []byte) {
	body := awsJSONString(bodyBytes)
	action := awsActionOf(r.Header.Get("X-Amz-Target"))
	switch action {
	case "GetRegions":
		writeJSON2(w, 200, map[string]any{"regions": []any{
			map[string]any{"name": "us-east-1", "displayName": "US East (N. Virginia)"},
		}})
	case "GetBundles":
		writeJSON2(w, 200, map[string]any{"bundles": []any{
			map[string]any{"bundleId": "nano_3_0", "price": 3.5, "cpuCount": 1, "ramSizeInGb": 0.5, "diskSizeInGb": 20, "isActive": true, "instanceType": "nano"},
			map[string]any{"bundleId": "micro_3_0", "price": 4.5, "cpuCount": 1, "ramSizeInGb": 1, "diskSizeInGb": 40, "isActive": true, "instanceType": "micro"},
		}})
	case "GetBlueprints":
		writeJSON2(w, 200, map[string]any{"blueprints": []any{
			map[string]any{"blueprintId": "ubuntu_24_04", "name": "Ubuntu 24.04", "platform": "LINUX", "isActive": true},
			map[string]any{"blueprintId": "amazon_linux_2023", "name": "Amazon Linux 2023", "platform": "LINUX", "isActive": true},
		}})
	case "GetKeyPairs":
		writeJSON2(w, 200, map[string]any{"keyPairs": []any{map[string]any{"name": "mock-key"}}})
	case "GetInstances":
		items := []any{}
		for _, name := range sp.lsOrder {
			if inst, ok := sp.lightsail[name]; ok {
				items = append(items, awsLSInstanceMap(inst))
			}
		}
		writeJSON2(w, 200, map[string]any{"instances": items})
	case "GetInstance":
		inst, ok := sp.lightsail[awsStrField(body, "instanceName")]
		if !ok {
			writeJSON2(w, 404, map[string]string{"message": "instance not found"})
			return
		}
		writeJSON2(w, 200, map[string]any{"instance": awsLSInstanceMap(inst)})
	case "CreateInstances":
		blueprintID := awsStrField(body, "blueprintId")
		bundleID := awsStrField(body, "bundleId")
		az := awsStrField(body, "availabilityZone")
		if az == "" {
			az = "us-east-1a"
		}
		names := awsStrSliceField(body, "instanceNames")
		operations := []any{}
		for _, name := range names {
			m.seq++
			cpu, ram, disk := awsLSBundleSpecs(bundleID)
			inst := &awsLSInstance{
				Name: name, BlueprintID: blueprintID, BundleID: bundleID, State: "running",
				PublicIP: "192.0.2." + itoa(10+m.seq%200), PrivateIP: "10.0.0." + itoa(10+m.seq%200),
				AZ: az, CreatedAt: time.Now().Unix(), CPUCount: cpu, RAMSizeInGb: ram, DiskSizeInGb: disk,
			}
			if _, exists := sp.lightsail[name]; !exists {
				sp.lsOrder = append(sp.lsOrder, name)
			}
			sp.lightsail[name] = inst
			operations = append(operations, map[string]any{"id": "op1", "resourceName": name, "status": "Succeeded"})
		}
		writeJSON2(w, 200, map[string]any{"operations": operations})
	case "StartInstance", "StopInstance", "RebootInstance":
		if inst, ok := sp.lightsail[awsStrField(body, "instanceName")]; ok {
			if action == "StopInstance" {
				inst.State = "stopped"
			} else {
				inst.State = "running"
			}
		}
		writeJSON2(w, 200, map[string]any{})
	case "DeleteInstance":
		name := awsStrField(body, "instanceName")
		delete(sp.lightsail, name)
		writeJSON2(w, 200, map[string]any{})
	case "OpenPortsInstance":
		writeJSON2(w, 200, map[string]any{})
	default:
		writeJSON2(w, 400, map[string]string{"message": "unknown Lightsail action: " + action})
	}
}

func awsLSBundleSpecs(bundleID string) (cpu int, ram float64, disk int) {
	switch bundleID {
	case "micro_3_0":
		return 1, 1, 40
	default:
		return 1, 0.5, 20
	}
}

func awsLSInstanceMap(inst *awsLSInstance) map[string]any {
	return map[string]any{
		"name":             inst.Name,
		"state":            map[string]any{"name": inst.State},
		"blueprintId":      inst.BlueprintID,
		"bundleId":         inst.BundleID,
		"publicIpAddress":  inst.PublicIP,
		"privateIpAddress": inst.PrivateIP,
		"location":         map[string]any{"availabilityZone": inst.AZ},
		"createdAt":        inst.CreatedAt,
		"hardware": map[string]any{
			"cpuCount":    inst.CPUCount,
			"ramSizeInGb": inst.RAMSizeInGb,
			"disks":       []any{map[string]any{"sizeInGb": inst.DiskSizeInGb}},
		},
	}
}

// ---------------- SSM（JSON） ----------------

func (m *MockAWS) handleSSM(w http.ResponseWriter, r *http.Request, sp *awsSpace, bodyBytes []byte) {
	body := awsJSONString(bodyBytes)
	name := awsStrField(body, "Name")
	if name == "" {
		name = awsStrField(body, "name")
	}
	writeJSON2(w, 200, map[string]any{"Parameter": map[string]any{"Name": name, "Value": "ami-0mock1234"}})
}

// ---------------- Billing（JSON） ----------------

func awsCreditMap() map[string]any {
	start := time.Now().Unix()
	amount := map[string]any{"currencyCode": "USD", "currencyAmount": "100.00"}
	return map[string]any{
		"creditType":      "Promotion",
		"description":     "AWS promotional credit",
		"initialAmount":   amount,
		"remainingAmount": amount,
		"startDate":       start,
		"endDate":         start + 180*24*3600,
		"creditStatus":    "ACTIVE",
		"creditId":        "1001",
	}
}

func (m *MockAWS) handleBilling(w http.ResponseWriter, r *http.Request, sp *awsSpace, ak string, bodyBytes []byte) {
	body := awsJSONString(bodyBytes)
	target := r.Header.Get("X-Amz-Target")
	isRedeem := strings.Contains(target, "Redeem") || strings.Contains(r.URL.Path, "Redeem") ||
		body["promoCode"] != nil || body["PromoCode"] != nil
	if isRedeem {
		promo := awsStrField(body, "promoCode")
		if promo != "GOODPROMO" {
			writeJSON2(w, 400, map[string]string{"message": "invalid promo code"})
			return
		}
		if !sp.redeemed {
			sp.redeemed = true
			sp.credits = append(sp.credits, awsCreditMap())
		}
		writeJSON2(w, 200, map[string]any{"creditId": "1001", "creditStatus": "ACTIVE"})
		return
	}
	credits := sp.credits
	if len(credits) == 0 && strings.Contains(strings.ToUpper(ak), "CREDIT") {
		credits = []map[string]any{awsCreditMap()}
	}
	if credits == nil {
		credits = []map[string]any{}
	}
	out := make([]any, 0, len(credits))
	for _, c := range credits {
		out = append(out, c)
	}
	writeJSON2(w, 200, map[string]any{"credits": out})
}
