package aws

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"vultr-panel/internal/provider"
)

// Billing API 的调用形状已核对官方文档：
// docs.aws.amazon.com/aws-cost-management APIReference_billing_GetCredits 与
// APIReference_billing_RedeemCredits 请求/响应页，以及 AWS CLI billing
// get-credits/redeem-credits 对应的 botocore billing-2023-09-07 服务模型
// （protocol=json、targetPrefix=AWSBilling、endpointPrefix=billing）。
// 端点 billing.us-east-1.amazonaws.com 由 sign.go 的 endpointFor 按 billing
// 特例返回；X-Amz-Target 取 targetPrefix+"."+操作名：AWSBilling.GetCredits、
// AWSBilling.RedeemCredits。

// stsAPIVersion 是 STS Query 协议版本。
const stsAPIVersion = "2011-06-15"

// billingTimestamp 是 Billing API 的时间戳：JSON 协议下为 Unix 秒数（数字）。
// 同时容忍字符串形态（纯数字或 RFC3339），防服务端返回差异。
type billingTimestamp struct {
	time.Time
}

// UnmarshalJSON 解析 Unix 秒数或字符串时间。
func (t *billingTimestamp) UnmarshalJSON(data []byte) error {
	text := strings.TrimSpace(string(data))
	if text == "" || text == "null" {
		t.Time = time.Time{}
		return nil
	}
	if unquoted, err := strconv.Unquote(text); err == nil {
		text = strings.TrimSpace(unquoted)
	}
	if seconds, err := strconv.ParseInt(text, 10, 64); err == nil {
		t.Time = time.Unix(seconds, 0).UTC()
		return nil
	}
	if seconds, err := strconv.ParseFloat(text, 64); err == nil {
		t.Time = time.Unix(int64(seconds), 0).UTC()
		return nil
	}
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return fmt.Errorf("解析 Billing 时间戳 %q: %w", text, err)
	}
	t.Time = parsed.UTC()
	return nil
}

// billingAmount 是 Billing 的金额结构（currencyAmount 为十进制字符串）。
type billingAmount struct {
	CurrencyCode   string `json:"currencyCode"`
	CurrencyAmount string `json:"currencyAmount"`
}

// billingCreditData 是 GetCredits 响应中单条 CreditData 的子集（仅面板映射所需字段）。
type billingCreditData struct {
	CreditType      string           `json:"creditType"`
	Description     string           `json:"description"`
	RemainingAmount billingAmount    `json:"remainingAmount"`
	EndDate         billingTimestamp `json:"endDate"`
	CreditStatus    string           `json:"creditStatus"`
}

// creditEnabled 判断赠金是否启用：状态为空、ENABLED 或 ACTIVE 类均视为启用
// （官方枚举为 ENABLED/DISABLED；ACTIVE 为兼容写法）。
func creditEnabled(status string) bool {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "", "ENABLED", "ACTIVE":
		return true
	}
	return false
}

// CallerIdentity 用 STS GetCallerIdentity 取当前凭证的账号 ID 与 ARN。
// STS 不走 JSONDo（Query 协议），在此直接构造表单请求并以 service=sts 签名。
func (c *Client) CallerIdentity(ctx context.Context) (accountID, arn string, err error) {
	region := c.Cred.RegionOr()

	form := url.Values{}
	form.Set("Action", "GetCallerIdentity")
	form.Set("Version", stsAPIVersion)
	body := []byte(form.Encode())

	ctx, cancel := c.withTimeout(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpointFor(c.BaseOverride, "sts", region), bytes.NewReader(body))
	if err != nil {
		return "", "", fmt.Errorf("aws sts: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	signV4(req, c.Cred, "sts", region, body)

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", "", networkError("sts", err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", networkError("sts", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", "", parseAWSError("sts", resp.StatusCode, raw)
	}

	var parsed struct {
		XMLName xml.Name `xml:"GetCallerIdentityResponse"`
		Result  struct {
			Account string `xml:"Account"`
			Arn     string `xml:"Arn"`
		} `xml:"GetCallerIdentityResult"`
	}
	if err := xml.Unmarshal(raw, &parsed); err != nil {
		return "", "", fmt.Errorf("aws sts: 解析 GetCallerIdentity 响应: %w", err)
	}
	return strings.TrimSpace(parsed.Result.Account), strings.TrimSpace(parsed.Result.Arn), nil
}

// GetCredits 经 Billing API GetCredits 查账号赠金，映射为 provider.Promotion 列表。
// 仅 remaining>0 且状态启用（为空/ENABLED/ACTIVE）的条目入选；
// 金额字符串解析为浮点，到期日格式化为 YYYY-MM-DD（UTC）。
func (c *Client) GetCredits(ctx context.Context, accountID string) ([]provider.Promotion, error) {
	if strings.TrimSpace(accountID) == "" {
		return nil, fmt.Errorf("aws billing: accountId 为空")
	}
	now := time.Now()
	in := map[string]any{
		"accountId":        strings.TrimSpace(accountID),
		"startDate":        now.AddDate(0, 0, -365).Unix(),
		"endDate":          now.Unix(),
		"payerAccountFlag": false,
	}
	var out struct {
		Credits []billingCreditData `json:"credits"`
	}
	if err := c.JSONDo(ctx, "billing", "us-east-1", "AWSBilling.GetCredits", in, &out); err != nil {
		return nil, err
	}

	promotions := make([]provider.Promotion, 0, len(out.Credits))
	for _, credit := range out.Credits {
		remaining, err := strconv.ParseFloat(strings.TrimSpace(credit.RemainingAmount.CurrencyAmount), 64)
		if err != nil || remaining <= 0 {
			continue
		}
		if !creditEnabled(credit.CreditStatus) {
			continue
		}
		summary := strings.TrimSpace(credit.Description)
		if summary == "" {
			if creditType := strings.TrimSpace(credit.CreditType); creditType != "" {
				summary = creditType + " 赠金"
			} else {
				summary = "赠金"
			}
		}
		expireDate := ""
		if !credit.EndDate.Time.IsZero() {
			expireDate = credit.EndDate.Time.UTC().Format("2006-01-02")
		}
		promotions = append(promotions, provider.Promotion{
			Summary:         summary,
			CreditRemaining: remaining,
			ExpireDate:      expireDate,
			ServiceType:     strings.TrimSpace(credit.CreditType),
		})
	}
	return promotions, nil
}

// RedeemCredits 经 Billing API RedeemCredits 兑换赠金码，成功后赠金自动入账抵扣后续账单。
// promoCode 为空直接返回 nil（无码可兑不算错误）。
func (c *Client) RedeemCredits(ctx context.Context, promoCode string) error {
	promoCode = strings.TrimSpace(promoCode)
	if promoCode == "" {
		return nil
	}
	in := map[string]string{"promoCode": promoCode}
	return c.JSONDo(ctx, "billing", "us-east-1", "AWSBilling.RedeemCredits", in, nil)
}
