package state

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/frameless-lab/tokilife/internal/assets"
	"github.com/frameless-lab/tokilife/internal/media"
	"github.com/frameless-lab/tokilife/internal/taxonomy"
	"github.com/frameless-lab/tokilife/internal/wardrobe"
)

var (
	outfitChangeRe  = regexp.MustCompile(`(换套衣服|换身衣服|换件衣服|换穿搭|换个穿搭|换装|穿别的|去换衣服|今天穿什么|看看穿搭|换一套|穿.*风)`)
	explicitLifeRe  = regexp.MustCompile(`(在干嘛|干啥呢|干嘛呢|在做什么|在忙什么|你在哪|人在哪|在哪儿|看看你|发张自拍|自拍|拍张照|去哪玩|摸鱼完没|还在干嘛|换个地方|别的地方|去别处|逛逛|换个姿势|再拍一张|再发一张|动图|动一动|会动的|gif|GIF)`)
	explicitMediaRe = regexp.MustCompile(
		`(?i)看看你|还想看(?:你|照|一张|照片|相片|图片|自拍|动图|试穿照|试穿图)` +
			`|(?:拍|发)(?:给)?我?(?:一?张|个)` +
			`|(?:拍|发)(?:给)?我?(?:照片|相片|图片|自拍|动图|试穿照|试穿图|对镜照|生活照)` +
			`|发(?:给)?我?看看|给我看看` +
			`|(?:想看|想看看|给我看|看看|来(?:一?张|个)).{0,16}(?:照片|相片|图片|自拍|动图|gif|试穿照|试穿图|对镜照|生活照|的图)` +
			`|^(?:那就|快|再)?(?:给我|让我)看看[吧呀嘛呗！!？?。~～]*$`,
	)
	keepOutfitRe = regexp.MustCompile(
		`(?:别|不要|不用|不许|不准|不想)换(?:衣|装|穿搭|这套|那套|[，。！,!]|$)` +
			`|(?:刚才|刚刚|之前|原来|同一|上一|现在)的?(?:那|这)?(?:套|件|身|样|衣服|穿搭)` +
			`|(?:这|那)一?(?:套|件|身)|同样的(?:衣服|穿搭)|穿搭不变`,
	)
	nonRefusalBieRe = regexp.MustCompile(`特别|分别|区别|类别|级别|别人|别处|别的|告别|识别|性别|个别`)
	nonVerbFaRe     = regexp.MustCompile(`沙发|头发|长发|短发|卷发|白发|黑发|金发|染发|发型|发丝|发夹|发卡|发饰|发带|发箍|发量|发质`)
	declinePhotoRe  = regexp.MustCompile(
		`(?i)(?:先别|千万别|别|不用|不必|不要|不想|无需|不准|不许|不需要|没必要|不看|不拍|不发|不试穿)[^，。！？?!]{0,6}?` +
			`(?:试穿|试衣|重发|重新发|再发|再拍|拍照|拍张|拍一|发张|发一|发个|发给我|发我|发出来|发照片|发图|发视频|发|拍|看|来张|来一|照片|相片|自拍|动图|gif|试穿照|试穿图|对镜照|生活照|视频|照|图)` +
			`|(?:^|[，。！？?!\s])(?:今天|现在|暂时|待会|等会|先|还是|算了)?(?:我)?(?:不|别)(?:再|想)?(?:试穿|试衣|试了|看了|发了|拍了|要了)(?:了|啦|吧|呀|啊|嘛)*[。！!，,\s]*$` +
			`|^(?:算了|还是算了|不必了|不用了|不要了|不想要了|不看了|不发了|不试穿了|不试了)[吧呀啊嘛了呢。！!，,\s]*$`,
	)
	mediaEchoQuestionRe = regexp.MustCompile(
		`(?i)(?:你|您|刚才|刚刚|之前|前面|上次).{0,8}(?:说|讲|提|答应|问).{0,16}(?:拍|发|给|看|要).{0,10}(?:照片|相片|照|图|自拍|动图|gif|试穿照|试穿图|视频)[^，。！？?!]{0,6}(?:吗|嘛|么|？|\?)` +
			`|(?:你|您|刚才|刚刚|之前).{0,8}(?:说|讲|提|答应).{0,12}(?:要|会)?(?:给我|帮我)?(?:发|拍|给|看)[^，。！？?!]{0,10}(?:吗|嘛|么|？|\?)`,
	)
	positiveDirectiveRe = regexp.MustCompile(
		`(?i)(?:拍|发)(?:给)?我?(?:一?张|个)` +
			`|(?:拍|发)(?:给)?我?(?:照片|相片|图片|自拍|动图|试穿照|试穿图|对镜照|生活照)` +
			`|发(?:给)?我?看看|给我看看|让我看看|看看你(?:$|[啊呀吧嘛！!。？?，,\s])` +
			`|(?:发|拍|传)(?:给)?我(?:吧|呀|啊|嘛|一下|过来|来|一张|张|照片|图)?(?:[吧呀啊嘛！!。，,\s]|$)` +
			`|来(?:一?张|个)(?:新的)?(?:[吧呀啊嘛！!。，,\s]|$|照片|图)`,
	)
	countPhotoQuestionRe = regexp.MustCompile(
		`(?i)(?:多少|几)(?:张|个|幅|份)?[^，。！？?!]{0,16}(?:照片|相片|照|图|自拍|动图|gif|试穿照|试穿图)` +
			`|(?:照片|相片|照|图|自拍|动图|gif|试穿照|试穿图)[^，。！？?!]{0,6}(?:有)?(?:多少|几)(?:张|个|幅|份)?`,
	)
	tryOnIntentRe = regexp.MustCompile(`(?i)试穿|试衣|穿给我看看?|换一件看看|换一套看看|换套看看|试一下|试试看?|对镜试`)
	// tryOnPhotoNounRe masks "试穿照/试穿图" so describing an existing try-on photo is
	// not mistaken for a request to try something on.
	tryOnPhotoNounRe = regexp.MustCompile(`试穿(?:照片|相片|图片|照|图)`)
	// negatedSendStatementRe matches statements denying that the user asked for media,
	// e.g. "我没叫你发张照片"; the quoted verb is not a new request.
	negatedSendStatementRe = regexp.MustCompile(
		`(?:我|我们)?(?:没|没有|并未|并没有|从没|从来没)(?:有)?(?:叫|让|要求|请|说|跟)(?:过)?(?:你|您)?.{0,8}(?:拍|发|给|看|传|要)`,
	)
	// retrospectiveSendRe matches descriptions of a photo the assistant already sent,
	// e.g. "你刚才发给我一张照片" / "你刚才发给我一张照片，对吗？".
	retrospectiveSendRe = regexp.MustCompile(
		`(?:你|您)(?:刚才|刚刚|刚|之前|前面|上次|已经|昨天|昨晚).{0,10}(?:拍|发|传|给).{0,10}(?:照片|相片|图片|自拍|动图|gif|试穿照|试穿图|对镜照|生活照|照|图)` +
			`|(?:刚才|刚刚|之前|前面|上次)(?:你|您)?.{0,10}(?:拍|发|传|给).{0,10}(?:照片|相片|图片|自拍|动图|gif|试穿照|试穿图|对镜照|生活照|照|图)` +
			`|^(?:你|您)(?:刚才|刚刚|刚|之前|上次|已经)?(?:拍|发|传)给(?:了)?我(?:一?张|个)?(?:照片|相片|图片|自拍|动图|gif|试穿照|试穿图|对镜照|生活照|照|图)`,
	)
	// mediaReasonQuestionRe matches a question asking why or about the reason for sending a
	// photo; such follow-ups never authorize a new delivery.
	mediaReasonQuestionRe = regexp.MustCompile(
		`(?:问(?:一下|一问|问看|问)?|打听(?:一下)?|想知道|为什么|为何|为啥|干嘛|什么原因|啥原因|为了什么)[^，。！？?!]{0,24}(?:拍|发|传|给)[^，。！？?!]{0,16}(?:照片|相片|图片|照|图|自拍|动图|gif|试穿照|试穿图)` +
			`|(?:拍|发|传)[^，。！？?!]{0,16}(?:照片|相片|图片|照|图|自拍|动图|gif|试穿照|试穿图)[^，。！？?!]{0,10}(?:的原因|为什么|为何|为啥|干嘛|什么原因|啥原因|为了什么)` +
			`|(?:照片|相片|图片|照|图|自拍|动图|gif|试穿照|试穿图)[^，。！？?!]{0,12}(?:为什么|为何|为啥|干嘛|什么原因|啥原因|为了什么)[^，。！？?!]{0,10}(?:重发|重新发|再发)` +
			`|(?:为什么|为何|为啥|干嘛|什么原因|啥原因|为了什么)[^，。！？?!]{0,16}(?:照片|相片|图片|照|图|自拍|动图|gif|试穿照|试穿图)[^，。！？?!]{0,8}(?:重发|重新发|再发)`,
	)
	// staticPhotoRe matches an explicit request for static (non-GIF) material.
	staticPhotoRe = regexp.MustCompile(`(?i)静态|静止(?:的)?(?:照片|相片|图片|图)?`)
	// mediaTypeSupplementFillRe lists the format qualifiers, polite wording and particles
	// allowed in a bare media-type supplement clause such as "要动图哈" or "麻烦用 GIF 格式".
	mediaTypeSupplementFillRe = regexp.MustCompile(`(?i)麻烦你?|拜托|帮忙|帮我|给我|谢谢|请用|请|用|发成|做成|弄成|改成|换成|采用|只要|只能|必须|需要|想要|要是|得是|可以|行吗|好吗|格式|类型|形式|素材|图片|文件|照片|相片|要|得|是|的|了|吧|呀|啊|嘛|哦|呢|就|行|好|吗|哈|啦|咯|呗|嗯|噢|张|个|一|我|[\s:：,，。;；!！?？~～_\-—()（）「」『』"“”'‘’]+`)
	// bareContinuationFillRe lists the filler words allowed in a bare follow-up request
	// such as "再来一张" or "麻烦再来一张" that carries no new material condition of its own.
	bareContinuationFillRe = regexp.MustCompile(`(?i)麻烦你?|拜托|劳驾|帮忙|帮我|给我|谢谢|请|你|您|重新|继续|接着|再来?|又|还|多|再|发|来|拍|看|给|要|换|张|个|一|1|新|的|吧|呀|啊|嘛|哈|啦|咯|呗|嗯|哦|呢|了|就|下|次|想|点|图片|照片|相片|图|照|自拍|试穿照|试穿图|[\s:：,，。;；!！?？~～_\-—()（）「」『』"“”'‘’]+`)
	// intentClauseRe splits user text into clauses so a recall clause followed by a fresh
	// request is judged by the new request rather than the recall.
	intentClauseRe = regexp.MustCompile(`[，,。；;！!？?\n]+`)
	outingUsageRe  = regexp.MustCompile(`出门(?:的(?:衣服|穿搭|装扮|装束|服装|外套|搭配|选择)|穿(?:的)?|装)|穿(?:着)?出门`)
	outfitUsageRe  = regexp.MustCompile(`穿|穿搭|衣服|外套|裙子|裤子|装扮|搭配|试穿|试衣`)
	resendMediaRe  = regexp.MustCompile(
		`(?:重发|重新发|再发)(?:一下|一遍|一次)?(?:刚才|刚刚|上次|之前)?(?:的)?(?:那张|上一张|原图|原照)` +
			`|(?:那张|上一张|原图|原照).{0,8}(?:重发|重新发|再发|再看)` +
			`|^(?:请|麻烦你)?(?:重发|重新发|再发一遍|再发一次)(?:一下|一遍|一次)?[吧呀嘛呗！!？?。]*$`,
	)
	changePlaceRe         = regexp.MustCompile(`(换个地方|别的地方|去别处|换个场景|别待在这|出去逛逛|去逛逛)`)
	changePoseRe          = regexp.MustCompile(`(换个姿势|换个角度|再(?:拍|发|来|看)(?:一)?张|来张新的|换张图|换一张)`)
	preferChibiRe         = regexp.MustCompile(`(Q版|q版|拍立得|卡通|萌版|小人)`)
	preferGIFRe           = regexp.MustCompile(`(?i)(动图|动一动|会动的|gif)`)
	wantMoreRe            = regexp.MustCompile(`^还想看[！!？?。呀嘛~～]*$`)
	photoExistsQuestionRe = regexp.MustCompile(
		`(?i)(?:还)?有(?:没有|什么|啥|几张|哪些|多少)?[^，。！？?!]{0,16}(?:照片|相片|照|图|自拍|动图|gif|试穿照|试穿图)[^，。！？?!]{0,6}(?:吗|嘛|么|？|\?)`,
	)
	photoListQuestionRe = regexp.MustCompile(
		`(?i)有(?:哪些|什么|啥|哪几张|哪几种)[^，。！？?!]{0,16}(?:照片|相片|图片|照|图|自拍|动图|gif|试穿照|试穿图)`,
	)
	photoCapabilityQuestionRe = regexp.MustCompile(
		`(?i)(?:能不能|能|可以|能否|可不可以)(?:给我)?[^，。！？?!]{0,16}(?:照片|相片|照|图|自拍|动图|gif|试穿照|试穿图)[^，。！？?!]{0,6}(?:吗|嘛|么|？|\?)` +
			`|^(?:能不能|能否|可不可以).{0,16}(?:发|拍|给|看).{0,16}(?:照片|相片|照|图|自拍|动图|gif|试穿照|试穿图)`,
	)
	followUpPhotoRe = regexp.MustCompile(
		`(?:再|又|还)(?:发|来|给|看|拍|要)(?:我)?(?:一|1)?张` +
			`|还想看|还有(?:吗|没有|别的|其他)|同一组|同组|接着发|继续发|再来一张|换(?:个姿势|个角度|张图|一张)|来张新的|再拍一张`,
	)
	safeCIDRe = regexp.MustCompile(`[^A-Za-z0-9_\-]+`)
)

// LifeIntent captures parsed user intent flags from natural language text.
type LifeIntent struct {
	Explicit      bool
	ExplicitMedia bool
	ChangePlace   bool
	ChangePose    bool
	PreferChibi   bool
	PreferGIF     bool
}

// IsOutfitChangeQuery returns true if text asks about changing/checking outfits.
func IsOutfitChangeQuery(text string) bool {
	return outfitChangeRe.MatchString(text)
}

// IsMediaDeclineRequest reports an explicit refusal to send/show photos or try-on previews.
func IsMediaDeclineRequest(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	// Words like 特别/别人/别处/别的 contain 别 but are not refusals.
	cleaned := nonRefusalBieRe.ReplaceAllString(s, " ")
	return declinePhotoRe.MatchString(cleaned)
}

func hasMediaNoun(textLow string) bool {
	for _, noun := range []string{"照片", "相片", "图片", "自拍", "动图", "gif", "试穿照", "试穿图", "对镜照", "生活照", "照", "图"} {
		if strings.Contains(textLow, noun) {
			return true
		}
	}
	return false
}

// mediaIntentText masks nouns such as 沙发/头发 so their 发 character is not mistaken
// for a send verb when matching media intent.
func mediaIntentText(text string) string {
	if !strings.Contains(text, "发") {
		return text
	}
	return nonVerbFaRe.ReplaceAllStringFunc(text, func(s string) string {
		return strings.ReplaceAll(s, "发", "□")
	})
}

func hasPositiveSendDirective(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if IsMediaDeclineRequest(s) {
		return false
	}
	for _, clause := range intentClauses(s) {
		lowClause := strings.ToLower(clause)
		if mediaEchoQuestionRe.MatchString(lowClause) || isNonRequestMediaStatement(clause) {
			continue
		}
		masked := mediaIntentText(clause)
		low := strings.ToLower(masked)
		if resendMediaRe.MatchString(low) || positiveDirectiveRe.MatchString(masked) {
			return true
		}
	}
	return false
}

// hasResendDirective reports whether a clause explicitly asks to resend prior media.
// Reason and echo questions, or recall clauses that merely mention resending, never
// authorize a redelivery; only a fresh request clause in this turn does.
func hasResendDirective(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" || IsMediaDeclineRequest(s) {
		return false
	}
	for _, clause := range intentClauses(s) {
		lowClause := strings.ToLower(clause)
		if mediaEchoQuestionRe.MatchString(lowClause) || isNonRequestMediaStatement(clause) {
			continue
		}
		if resendMediaRe.MatchString(strings.ToLower(mediaIntentText(clause))) {
			return true
		}
	}
	return false
}

// intentClauses splits text on clause punctuation, dropping empty segments.
func intentClauses(text string) []string {
	parts := intentClauseRe.Split(strings.TrimSpace(text), -1)
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// isNonRequestMediaStatement reports a clause that mentions sending/showing media only to
// deny a request or recall a photo already sent; it must not authorize media.
func isNonRequestMediaStatement(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	if negatedSendStatementRe.MatchString(low) || mediaReasonQuestionRe.MatchString(low) {
		return true
	}
	return retrospectiveSendRe.MatchString(low)
}

// requestClauses drops clauses that only recall, deny, echo or ask about an earlier
// send, keeping the clauses that can carry a current request.
func requestClauses(text string) []string {
	var out []string
	for _, clause := range intentClauses(text) {
		lowClause := strings.ToLower(clause)
		if mediaEchoQuestionRe.MatchString(lowClause) || isNonRequestMediaStatement(clause) {
			continue
		}
		out = append(out, clause)
	}
	return out
}

// isCurrentMediaClause reports whether a clause is this turn's explicit media request,
// resend directive or availability inquiry, rather than recap or commentary.
func isCurrentMediaClause(clause string) bool {
	lowClause := strings.ToLower(clause)
	if mediaEchoQuestionRe.MatchString(lowClause) || isNonRequestMediaStatement(clause) {
		return false
	}
	masked := mediaIntentText(clause)
	lowMasked := strings.ToLower(masked)
	if resendMediaRe.MatchString(lowMasked) || positiveDirectiveRe.MatchString(masked) ||
		explicitMediaRe.MatchString(masked) || changePoseRe.MatchString(masked) {
		return true
	}
	return IsPhotoAvailabilityInquiry(clause)
}

// isMediaTypeSupplementClause reports a bare format qualification such as "要动图" or
// "格式要 GIF". Such a clause can only qualify the immediately preceding explicit
// request; on its own it never authorizes a delivery.
func isMediaTypeSupplementClause(clause string) bool {
	s := strings.TrimSpace(clause)
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	if mediaEchoQuestionRe.MatchString(low) || isNonRequestMediaStatement(clause) {
		return false
	}
	if !preferGIFRe.MatchString(s) && !staticPhotoRe.MatchString(s) {
		return false
	}
	rest := preferGIFRe.ReplaceAllString(s, "")
	rest = staticPhotoRe.ReplaceAllString(rest, "")
	rest = mediaTypeSupplementFillRe.ReplaceAllString(rest, "")
	return rest == ""
}

// isBareContinuationClause reports a short follow-up such as "再来一张" that only
// continues the prior request. A follow-up naming a new material condition, such as
// "再发一张风衣日常照", is a fresh request and must not inherit the prior media type.
func isBareContinuationClause(clause string) bool {
	s := strings.TrimSpace(clause)
	if s == "" {
		return false
	}
	low := strings.ToLower(s)
	if !(wantMoreRe.MatchString(s) || followUpPhotoRe.MatchString(low) || changePoseRe.MatchString(s)) {
		return false
	}
	rest := bareContinuationFillRe.ReplaceAllString(s, "")
	return rest == ""
}

// naturalMediaTypeFlags derives explicit static/GIF requirements from the active
// request clause plus a bare format supplement immediately following it; format words
// in prior recall, reason or other request clauses are ignored. Structured flags are
// applied by the caller.
func naturalMediaTypeFlags(text string) (wantGIF, wantStatic bool) {
	type flagGroup struct {
		clause     string
		wantGIF    bool
		wantStatic bool
		hasType    bool
	}
	var groups []flagGroup
	prevRequest := false
	for _, clause := range intentClauses(text) {
		current := isCurrentMediaClause(clause)
		supplement := !current && prevRequest && isMediaTypeSupplementClause(clause)
		if current {
			groups = append(groups, flagGroup{clause: clause})
		}
		if !current && !supplement {
			prevRequest = false
			continue
		}
		group := &groups[len(groups)-1]
		if preferGIFRe.MatchString(clause) {
			group.wantGIF = true
			group.hasType = true
		}
		if staticPhotoRe.MatchString(clause) {
			group.wantStatic = true
			group.hasType = true
		}
		prevRequest = true
	}
	if len(groups) == 0 {
		return false, false
	}
	active := groups[len(groups)-1]
	if len(groups) > 1 && !active.hasType {
		if isBareContinuationClause(active.clause) {
			// A bare continuation such as "再来一张" keeps the preceding request's type.
			prev := groups[len(groups)-2]
			return prev.wantGIF, prev.wantStatic
		}
	}
	return active.wantGIF, active.wantStatic
}

func isTryOnRequestText(text string) bool {
	clauses := requestClauses(text)
	if len(clauses) == 0 {
		return false
	}
	masked := tryOnPhotoNounRe.ReplaceAllString(strings.Join(clauses, " "), " ")
	if strings.TrimSpace(masked) == "" {
		return false
	}
	return wardrobe.Detect(masked) == "try_on" || tryOnIntentRe.MatchString(masked)
}

// IsPhotoAvailabilityInquiry reports whether text only asks about photo availability or count.
// It must never authorize reserving or selecting a photo.
func IsPhotoAvailabilityInquiry(text string) bool {
	s := strings.TrimSpace(text)
	low := strings.ToLower(s)
	if low == "" || !hasMediaNoun(low) {
		return false
	}
	if mediaEchoQuestionRe.MatchString(low) || mediaReasonQuestionRe.MatchString(low) {
		return false
	}
	// A direct send/resend command mixed into the sentence is an explicit request,
	// e.g. “有没有照片，发一张给我”.
	if hasPositiveSendDirective(s) {
		return false
	}
	if countPhotoQuestionRe.MatchString(low) {
		return true
	}
	if strings.Contains(low, "有没有") || strings.Contains(low, "有木有") || photoListQuestionRe.MatchString(low) {
		return true
	}
	return photoExistsQuestionRe.MatchString(low) || photoCapabilityQuestionRe.MatchString(low)
}

// IsExplicitMediaRequest returns true if text explicitly asks for a photo/media unless declined.
func IsExplicitMediaRequest(text string) bool {
	s := strings.TrimSpace(text)
	if s == "" {
		return false
	}
	if IsMediaDeclineRequest(s) {
		return false
	}
	if hasPositiveSendDirective(s) {
		return true
	}
	if IsPhotoAvailabilityInquiry(s) {
		return false
	}
	for _, clause := range intentClauses(s) {
		lowClause := strings.ToLower(clause)
		if mediaEchoQuestionRe.MatchString(lowClause) || isNonRequestMediaStatement(clause) {
			continue
		}
		masked := mediaIntentText(clause)
		lowClause = strings.ToLower(masked)
		if explicitMediaRe.MatchString(masked) || changePoseRe.MatchString(masked) || resendMediaRe.MatchString(lowClause) {
			return true
		}
	}
	return false
}

// IsExplicitLifeQuery returns true if text explicitly asks about life status or media.
func IsExplicitLifeQuery(text string) bool {
	for _, clause := range intentClauses(text) {
		lowClause := strings.ToLower(clause)
		if mediaEchoQuestionRe.MatchString(lowClause) || isNonRequestMediaStatement(clause) {
			continue
		}
		if explicitLifeRe.MatchString(clause) {
			return true
		}
	}
	return IsExplicitMediaRequest(text)
}

// ParseLifeIntent extracts all life intent booleans from user text.
func ParseLifeIntent(text string) LifeIntent {
	preferGIF, _ := naturalMediaTypeFlags(text)
	return LifeIntent{
		Explicit:      IsExplicitLifeQuery(text),
		ExplicitMedia: IsExplicitMediaRequest(text),
		ChangePlace:   changePlaceRe.MatchString(text),
		ChangePose:    changePoseRe.MatchString(text) && !hasResendDirective(text),
		PreferChibi:   preferChibiRe.MatchString(text),
		PreferGIF:     preferGIF,
	}
}

// LifeConfig configures LifeEngine, decoupled from HTTP or host frameworks.
type LifeConfig struct {
	AssetsDir            string
	StateDir             string
	CooldownMinutes      int
	TryOnMinutes         int
	TryOnLimit           int
	PhotoLimit           int
	OnboardingPhotoLimit int
	StickyTTLSeconds     int
	RecentShuffleLimit   int
	Timezone             string
	ManifestPath         string
	CharacterID          string
	DefaultCharacterID   string
}

func (c *LifeConfig) withDefaults() LifeConfig {
	out := *c
	if out.TryOnMinutes <= 0 {
		out.TryOnMinutes = 120
	}
	if out.TryOnLimit <= 0 {
		out.TryOnLimit = 3
	}
	if out.PhotoLimit <= 0 {
		out.PhotoLimit = 2
	}
	if out.StickyTTLSeconds <= 0 {
		out.StickyTTLSeconds = 35 * 60
	}
	if out.RecentShuffleLimit <= 0 {
		out.RecentShuffleLimit = 6
	}
	if out.Timezone == "" {
		out.Timezone = "Asia/Shanghai"
	}
	if out.DefaultCharacterID == "" {
		out.DefaultCharacterID = assets.DefaultCharacterID
	}
	if out.CharacterID == "" {
		out.CharacterID = out.DefaultCharacterID
	}
	return out
}

// LifeStateStore abstracts reading and writing engine state (implemented by Transaction).
type LifeStateStore interface {
	Read() map[string]any
	Write(state map[string]any)
}

// LifeEngine is a pure visual middleware engine: it selects existing visual material,
// tracks delivery quotas/history, and never simulates or mutates character life state.
type LifeEngine struct {
	Config      LifeConfig
	StatePath   string
	TZ          *time.Location
	stateStore  LifeStateStore
	assetLoader func() []assets.Asset
	RNG         *rand.Rand
}

// NewLifeEngine constructs a LifeEngine with optional stateStore and assetLoader overrides.
func NewLifeEngine(cfg LifeConfig, stateStore LifeStateStore, assetLoader func() []assets.Asset) (*LifeEngine, error) {
	c := cfg.withDefaults()
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return nil, err
	}
	var statePath string
	if c.CharacterID == c.DefaultCharacterID {
		statePath = filepath.Join(c.StateDir, "life_state.json")
	} else {
		safe := strings.Trim(safeCIDRe.ReplaceAllString(c.CharacterID, "_"), "_")
		if safe == "" {
			safe = "character"
		}
		statePath = filepath.Join(c.StateDir, fmt.Sprintf("life_state.%s.json", safe))
	}
	return &LifeEngine{
		Config:      c,
		StatePath:   statePath,
		TZ:          loc,
		stateStore:  stateStore,
		assetLoader: assetLoader,
	}, nil
}

func (e *LifeEngine) randIntn(n int) int {
	if n <= 1 {
		return 0
	}
	if e.RNG != nil {
		return e.RNG.Intn(n)
	}
	return rand.Intn(n)
}

func (e *LifeEngine) loadAssets() []assets.Asset {
	activeCID := strings.TrimSpace(e.Config.CharacterID)
	defaultCID := strings.TrimSpace(e.Config.DefaultCharacterID)
	if activeCID == "" {
		activeCID = defaultCID
	}
	if e.assetLoader != nil {
		raw := e.assetLoader()
		filtered := make([]assets.Asset, 0, len(raw))
		for _, it := range raw {
			cid := strings.TrimSpace(it.CharacterID)
			if cid == "" {
				cid = defaultCID
			}
			if cid == activeCID {
				filtered = append(filtered, it)
			}
		}
		return filtered
	}
	return assets.LoadManifest(e.Config.AssetsDir, assets.LoadManifestOptions{
		ManifestPath:       e.Config.ManifestPath,
		DefaultCharacterID: defaultCID,
		FilterCharacterID:  activeCID,
	})
}

func (e *LifeEngine) now(nowDT *time.Time) time.Time {
	if nowDT != nil {
		return nowDT.In(e.TZ)
	}
	return time.Now().In(e.TZ)
}

func (e *LifeEngine) readRawState() map[string]any {
	if e.stateStore != nil {
		return e.stateStore.Read()
	}
	data, err := os.ReadFile(e.StatePath)
	if err != nil {
		return nil
	}
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil
	}
	return m
}

func (e *LifeEngine) saveState(st map[string]any) {
	st["cooldown_minutes"] = e.Config.CooldownMinutes
	if e.stateStore != nil {
		e.stateStore.Write(st)
		return
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(st); err == nil {
		_ = media.WriteBytesAtomic(e.StatePath, buf.Bytes())
	}
}

// loadState keeps historical/legacy fields intact on disk so existing user data is never deleted,
// but only visual business fields are ever read or written by this engine.
func (e *LifeEngine) loadState(todayStr string) map[string]any {
	raw := e.readRawState()
	st := map[string]any{}
	for k, v := range raw {
		st[k] = v
	}
	if len(raw) == 0 {
		st["date"] = todayStr
		st["first_seen_date"] = todayStr
		st["total_photos_sent"] = 0
		st["photo_window"] = map[string]any{}
		st["last_media_sent_at"] = ""
		st["recent_paths"] = []string{}
		st["recent_scene_tags"] = []string{}
		st["fittings"] = []any{}
		st["last_mode"] = "daily"
	}
	if _, ok := st["date"]; !ok {
		st["date"] = todayStr
	} else {
		st["date"] = todayStr
	}
	firstSeen := toString(raw["first_seen_date"])
	if firstSeen == "" {
		firstSeen = toString(raw["date"])
	}
	if firstSeen == "" {
		firstSeen = todayStr
	}
	st["first_seen_date"] = firstSeen
	st["total_photos_sent"] = toInt(raw["total_photos_sent"], 0)
	if pw, ok := raw["photo_window"].(map[string]any); ok && pw != nil {
		st["photo_window"] = pw
	} else if len(raw) == 0 {
		st["photo_window"] = map[string]any{}
	} else if _, exists := raw["photo_window"]; !exists {
		st["photo_window"] = map[string]any{}
	}
	recentPaths := toStringSlice(raw["recent_paths"])
	if len(recentPaths) > e.Config.RecentShuffleLimit {
		recentPaths = recentPaths[len(recentPaths)-e.Config.RecentShuffleLimit:]
	}
	st["recent_paths"] = recentPaths
	recentScenes := toStringSlice(raw["recent_scene_tags"])
	if len(recentScenes) > e.Config.RecentShuffleLimit {
		recentScenes = recentScenes[len(recentScenes)-e.Config.RecentShuffleLimit:]
	}
	st["recent_scene_tags"] = recentScenes
	st["last_media_sent_at"] = toString(raw["last_media_sent_at"])
	if f, ok := raw["fittings"]; ok {
		st["fittings"] = f
	} else if len(raw) == 0 {
		st["fittings"] = []any{}
	}
	lm := toString(raw["last_mode"])
	if lm == "" {
		lm = "daily"
	}
	st["last_mode"] = lm
	// Legacy life fields (daily_outfit/current_room/active_event/sticky_state/etc.) are
	// preserved verbatim when present in raw state, but are never read for decisions.
	return st
}

func (e *LifeEngine) effectiveWindowLimit(st map[string]any, todayStr string) int {
	base := e.Config.PhotoLimit
	ob := e.Config.OnboardingPhotoLimit
	if ob > base && toString(st["first_seen_date"]) == todayStr && toInt(st["total_photos_sent"], 0) < ob {
		return ob
	}
	return base
}

func (e *LifeEngine) cooldownRemaining(st map[string]any, nowDT time.Time) int {
	lastISO := strings.TrimSpace(toString(st["last_media_sent_at"]))
	if lastISO == "" || e.Config.CooldownMinutes <= 0 {
		return 0
	}
	lastDT, err := time.Parse(time.RFC3339, lastISO)
	if err != nil {
		lastDT, err = time.ParseInLocation("2006-01-02T15:04:05", lastISO, e.TZ)
		if err != nil {
			return 0
		}
	}
	elapsed := nowDT.Sub(lastDT).Seconds()
	if elapsed < 0 || elapsed >= float64(e.Config.CooldownMinutes*60) {
		return 0
	}
	remaining := float64(e.Config.CooldownMinutes*60) - elapsed
	if remaining < 1 {
		return 1
	}
	return int(math.Ceil(remaining))
}

func normalizeAssetScene(item assets.Asset) string {
	return taxonomy.NormalizeSceneTag(item.SceneTag, "default")
}

func inferSceneFromText(text string) string {
	low := strings.ToLower(text)
	if low == "" {
		return ""
	}
	best := ""
	bestLen := 0
	for _, group := range taxonomy.SceneTagKeywords {
		for _, kw := range group.Keywords {
			k := strings.ToLower(kw)
			if k == "" || !strings.Contains(low, k) {
				continue
			}
			if wardrobe.HasNegatedTerm(text, []string{"不要", "别", "不是", "不想"}, kw, 4) {
				continue
			}
			if l := len([]rune(k)); l > bestLen {
				bestLen = l
				best = group.Tag
			}
		}
	}
	if best == "" {
		return ""
	}
	return taxonomy.NormalizeSceneTag(best)
}

// sceneKeywordIsOutfitOrOccasion prevents outfit names/occasion words actually used in the
// user's text from being mistaken for explicit scene conditions. A scene word is not ignored
// merely because some unrelated catalog alias happens to contain it.
func sceneKeywordIsOutfitOrOccasion(keyword, text string, items []assets.Asset, mode string) bool {
	if mode == "try_on" {
		switch keyword {
		case "出门", "睡衣", "pajama":
			return true
		}
	}
	if keyword == "睡衣" || keyword == "pajama" {
		return true
	}
	lowText := strings.ToLower(text)
	if (keyword == "出门" || keyword == "outing") && outingUsageRe.MatchString(lowText) {
		return true
	}
	// Collect outfit names/aliases that contain the scene keyword and are actually used in
	// the text. Mask those spans and check whether the keyword still appears outside them:
	// only occurrences that are entirely inside an outfit token belong to the outfit.
	var tokens []string
	seen := map[string]bool{}
	for _, it := range items {
		all := make([]string, 0, 2+len(it.Aliases))
		all = append(all, it.Outfit, it.OutfitName)
		all = append(all, it.Aliases...)
		for _, token := range all {
			token = strings.ToLower(strings.TrimSpace(token))
			if token == "" || !strings.Contains(token, keyword) || seen[token] {
				continue
			}
			if !strings.Contains(lowText, token) {
				continue
			}
			// An alias that is just the scene word itself needs outfit context too.
			if token == keyword && !outfitUsageRe.MatchString(lowText) {
				continue
			}
			seen[token] = true
			tokens = append(tokens, token)
		}
	}
	if len(tokens) == 0 {
		return false
	}
	// Mask longer tokens first so a shorter alias cannot split a longer one.
	sort.Slice(tokens, func(i, j int) bool { return len([]rune(tokens[i])) > len([]rune(tokens[j])) })
	residual := lowText
	for _, token := range tokens {
		residual = strings.ReplaceAll(residual, token, " ")
	}
	return !strings.Contains(residual, keyword)
}

// inferRequestedSceneFromText extracts an explicit visual scene condition from text,
// ignoring negated scene words and scene words that belong to outfit/occasion names.
func inferRequestedSceneFromText(text string, items []assets.Asset, mode string) string {
	low := strings.ToLower(text)
	if low == "" {
		return ""
	}
	best := ""
	bestLen := 0
	for _, group := range taxonomy.SceneTagKeywords {
		for _, kw := range group.Keywords {
			k := strings.ToLower(kw)
			if k == "" || !strings.Contains(low, k) {
				continue
			}
			if wardrobe.HasNegatedTerm(text, []string{"不要", "别", "不是", "不想"}, kw, 4) {
				continue
			}
			if sceneKeywordIsOutfitOrOccasion(k, text, items, mode) {
				continue
			}
			if l := len([]rune(k)); l > bestLen {
				bestLen = l
				best = group.Tag
			}
		}
	}
	if best == "" {
		return ""
	}
	return taxonomy.NormalizeSceneTag(best)
}

func (e *LifeEngine) resolveVisualConditions(items []assets.Asset, pg map[string]any, text, sceneHint, outfitHint, mode string) (string, string, bool) {
	requestedScene := sceneHint
	if requestedScene == "" {
		requestedScene = inferRequestedSceneFromText(text, items, mode)
	}
	requestedOutfit := ""
	if outfitHint != "" {
		if isThisOutfitHint(outfitHint) {
			if pg != nil {
				requestedOutfit = toString(pg["outfit"])
			}
		} else {
			requestedOutfit = wardrobe.Resolve(items, outfitHint)
		}
		if requestedOutfit == "" {
			return requestedScene, "", true
		}
	} else if matchedOutfit, matched, unavailable := wardrobe.ResolveFromText(items, text); matched {
		if unavailable || matchedOutfit == "" {
			return requestedScene, "", true
		}
		requestedOutfit = matchedOutfit
	}
	return requestedScene, requestedOutfit, false
}

func (e *LifeEngine) countAvailablePhotos(items []assets.Asset, mode, scene, outfit string, outfitUnavailable, wantGIF, wantStatic bool) int {
	if outfitUnavailable {
		return 0
	}
	var dailyPool []assets.Asset
	if mode != "try_on" {
		dailyPool = filterDailyPool(items)
	}
	var previewPool []assets.Asset
	if mode == "try_on" || scene == "mirror" {
		for _, x := range items {
			if wardrobe.IsPreview(x) && !assets.IsEventAsset(x) && x.MediaType == "image" && normalizeAssetScene(x) == "mirror" {
				previewPool = append(previewPool, x)
			}
		}
	}
	pool := dailyPool
	if scene == "mirror" && mode != "try_on" {
		pool = append(append([]assets.Asset{}, dailyPool...), previewPool...)
	} else if mode == "try_on" {
		pool = previewPool
	}
	count := 0
	for _, it := range pool {
		if scene != "" && normalizeAssetScene(it) != scene {
			continue
		}
		if outfit != "" && it.Outfit != outfit {
			continue
		}
		if wantGIF && !assets.IsGIF(it) {
			continue
		}
		if wantStatic && assets.IsGIF(it) {
			continue
		}
		count++
	}
	return count
}

func isThisOutfitHint(hint string) bool {
	switch strings.TrimSpace(hint) {
	case "这套", "上一套", "这套衣服", "刚才那套", "这身", "这一套":
		return true
	}
	return false
}

func appendUniqueString(list []string, value string) []string {
	if value == "" {
		return list
	}
	for _, item := range list {
		if item == value {
			return list
		}
	}
	return append(list, value)
}

func stringSliceContains(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}

// photoGroup returns the visual-only same-group selection context if still valid.
func (e *LifeEngine) validPhotoGroup(st map[string]any, ts float64) map[string]any {
	pg, ok := st["photo_group"].(map[string]any)
	if !ok || pg == nil {
		return nil
	}
	if toFloat(pg["expires_at"]) <= ts {
		return nil
	}
	if toString(pg["media_path"]) == "" {
		return nil
	}
	return pg
}

func photoGroupSentPaths(pg map[string]any) []string {
	if pg == nil {
		return nil
	}
	return toStringSlice(pg["sent_paths"])
}

func (e *LifeEngine) updatePhotoGroup(st map[string]any, item assets.Asset, ts float64) {
	existing, _ := st["photo_group"].(map[string]any)
	same := existing != nil &&
		toFloat(existing["expires_at"]) > ts &&
		toString(existing["room"]) == item.Room &&
		toString(existing["time_slot"]) == item.TimeSlot &&
		toString(existing["outfit"]) == item.Outfit &&
		taxonomy.NormalizeSceneTag(toString(existing["scene_tag"]), "default") == normalizeAssetScene(item) &&
		toString(existing["media_type"]) == item.MediaType
	sent := []string{}
	createdAt := ts
	expiresAt := ts + float64(e.Config.StickyTTLSeconds)
	if same {
		sent = photoGroupSentPaths(existing)
		if v := toFloat(existing["created_at"]); v > 0 {
			createdAt = v
		}
		if v := toFloat(existing["expires_at"]); v > 0 {
			expiresAt = v
		}
	}
	sent = appendUniqueString(sent, item.AbsPath)
	st["photo_group"] = map[string]any{
		"item_id":    item.ID,
		"media_path": item.AbsPath,
		"room":       item.Room,
		"time_slot":  item.TimeSlot,
		"outfit":     item.Outfit,
		"scene_tag":  normalizeAssetScene(item),
		"media_type": item.MediaType,
		"activity":   item.Activity,
		"mode":       "daily",
		"sent_paths": sent,
		"created_at": createdAt,
		"updated_at": ts,
		"expires_at": expiresAt,
	}
}

func (e *LifeEngine) recordSentMedia(st map[string]any, now time.Time, item assets.Asset, ts, selectedAt float64) {
	if selectedAt <= 0 {
		selectedAt = ts
	}
	window, _ := st["photo_window"].(map[string]any)
	if window == nil || toFloat(window["end"]) <= selectedAt {
		window = map[string]any{
			"end":   selectedAt + float64(e.Config.StickyTTLSeconds),
			"count": 0,
		}
	}
	window["count"] = toInt(window["count"], 0) + 1
	st["photo_window"] = window
	st["last_mode"] = "daily"
	st["total_photos_sent"] = toInt(st["total_photos_sent"], 0) + 1
	st["last_media_sent_at"] = now.Format(time.RFC3339)

	var recent []string
	for _, p := range toStringSlice(st["recent_paths"]) {
		if p != item.AbsPath {
			recent = append(recent, p)
		}
	}
	recent = append(recent, item.AbsPath)
	if len(recent) > e.Config.RecentShuffleLimit {
		recent = recent[len(recent)-e.Config.RecentShuffleLimit:]
	}
	st["recent_paths"] = recent
	scene := normalizeAssetScene(item)
	recentScenes := append(toStringSlice(st["recent_scene_tags"]), scene)
	if len(recentScenes) > e.Config.RecentShuffleLimit {
		recentScenes = recentScenes[len(recentScenes)-e.Config.RecentShuffleLimit:]
	}
	st["recent_scene_tags"] = recentScenes
	e.updatePhotoGroup(st, item, ts)
}

// ConfirmDeliveryOptions holds parameters for ConfirmDelivery.
type ConfirmDeliveryOptions struct {
	MediaPath  string
	SceneTag   string
	SelectedAt float64
	Mode       string
	Outfit     string
	Resend     bool
	NowDT      *time.Time
}

// ConfirmDelivery records transport acceptance for an already reserved image.
// Only business counters / visual history are updated; legacy life fields are untouched.
func (e *LifeEngine) ConfirmDelivery(opts ConfirmDeliveryOptions) {
	now := e.now(opts.NowDT)
	ts := float64(now.UnixNano()) / 1e9
	st := e.loadState(now.Format("2006-01-02"))
	if opts.Resend {
		return
	}
	mode := opts.Mode
	if mode == "" {
		mode = "daily"
	}
	if mode == "try_on" {
		wardrobe.RecordPreview(st, ts, opts.Outfit, opts.MediaPath, float64(e.Config.TryOnMinutes*60))
		e.saveState(st)
		return
	}
	var item assets.Asset
	found := false
	for _, it := range e.loadAssets() {
		if opts.MediaPath != "" && it.AbsPath == opts.MediaPath {
			item = it
			found = true
			break
		}
	}
	if !found {
		scene := opts.SceneTag
		if scene == "" {
			scene = "default"
		}
		item = assets.Asset{
			ID:          "",
			AbsPath:     opts.MediaPath,
			Room:        "",
			TimeSlot:    "",
			Outfit:      opts.Outfit,
			SceneTag:    scene,
			MediaType:   "image",
			CharacterID: e.Config.CharacterID,
		}
	}
	e.recordSentMedia(st, now, item, ts, opts.SelectedAt)
	e.saveState(st)
}

func baseVisualResult() map[string]any {
	return map[string]any{
		"ok":                   true,
		"should_send_image":    false,
		"is_sticky":            false,
		"resend":               false,
		"daily_outfit":         "",
		"time_slot":            "",
		"scene_tag":            "",
		"outfit_id":            "",
		"item_id":              "",
		"media_path":           nil,
		"raw_media_path":       nil,
		"media_type":           "image",
		"activity":             "",
		"room":                 "",
		"active_event":         nil,
		"prompt_context":       "",
		"changes_daily_outfit": false,
		"limit_reached":        false,
	}
}

func removedModeResult(mode string) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "life_simulation_removed"
	res["message"] = "生活模拟已移除，本次无作用。"
	return res
}

func deliveryPendingResult(mode string) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "delivery_pending"
	res["message"] = "存在未决投递，本次不预留新照片。"
	return res
}

func noVisualRequestResult(mode string) map[string]any {
	res := baseVisualResult()
	res["ok"] = false
	res["mode"] = mode
	res["reason"] = "no_visual_request"
	res["message"] = "未请求视觉素材，未选择或发送照片。"
	return res
}

func photoInquiryResult(mode string, count int) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "photo_inquiry"
	res["available_photo_count"] = count
	res["has_photos"] = count > 0
	res["message"] = fmt.Sprintf("当前有 %d 张可用照片。", count)
	return res
}

func mediaDeclinedResult(mode string) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "media_declined"
	res["message"] = "已收到不发图请求，本次不预留或发送照片。"
	return res
}

func photoLimitResult(mode string, used, limit int, retryAfter int) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "photo_limit"
	res["limit_reached"] = true
	res["remaining"] = 0
	res["sent_count"] = used
	res["window_limit"] = limit
	if retryAfter > 0 {
		res["retry_after_seconds"] = retryAfter
	}
	res["message"] = "当前照片额度已用完。"
	return res
}

func cooldownResult(mode string, retryAfter, remaining int) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "cooldown"
	res["remaining"] = remaining
	res["retry_after_seconds"] = retryAfter
	res["message"] = "当前处于发图冷却期。"
	return res
}

func unavailableResult(mode, reason, sceneTag, outfitID string, used, limit int, extra map[string]any) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = reason
	res["scene_tag"] = sceneTag
	res["outfit_id"] = outfitID
	res["limit_reached"] = used >= limit
	remaining := limit - used
	if remaining < 0 {
		remaining = 0
	}
	res["remaining"] = remaining
	switch reason {
	case "scene_unavailable":
		res["message"] = "未找到符合条件的照片。"
	case "outfit_unavailable":
		res["message"] = "未找到符合该穿搭的可用照片。"
	case "no_second":
		res["message"] = "同组没有其他可用照片。"
	default:
		res["message"] = "未找到可用照片。"
	}
	for k, v := range extra {
		res[k] = v
	}
	return res
}

func noAssetResult(mode string) map[string]any {
	res := baseVisualResult()
	res["ok"] = false
	res["mode"] = mode
	res["reason"] = "no_asset"
	res["message"] = "当前没有可用照片。"
	return res
}

func resendUnavailableResult(mode string) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "no_previous_photo"
	res["message"] = "还没有已发送的照片可重发。"
	return res
}

func resendTypeUnavailableResult(mode string) map[string]any {
	res := baseVisualResult()
	res["mode"] = mode
	res["reason"] = "scene_unavailable"
	res["message"] = "未找到符合素材类型条件的原图。"
	return res
}

// requestedMediaTypeConstraint derives an explicit GIF/static media-type requirement from
// user text and structured flags. Unspecified requests leave both false.
func requestedMediaTypeConstraint(text string, opts EvaluateOptions) (wantGIF, wantStatic bool) {
	explicitGIF, explicitStatic := naturalMediaTypeFlags(text)
	wantGIF = opts.PreferGIF || explicitGIF
	wantStatic = !wantGIF && explicitStatic && !opts.SoftGIF
	return wantGIF, wantStatic
}

// lastFittingPath returns the most recent confirmed try-on preview path from state.
func lastFittingPath(st map[string]any) string {
	switch list := st["fittings"].(type) {
	case []any:
		for i := len(list) - 1; i >= 0; i-- {
			if m, ok := list[i].(map[string]any); ok {
				if p := strings.TrimSpace(toString(m["path"])); p != "" {
					return p
				}
			}
		}
	case []map[string]any:
		for i := len(list) - 1; i >= 0; i-- {
			if p := strings.TrimSpace(toString(list[i]["path"])); p != "" {
				return p
			}
		}
	}
	return ""
}

func findAssetByPath(items []assets.Asset, path string) (assets.Asset, bool) {
	path = strings.TrimSpace(path)
	if path == "" {
		return assets.Asset{}, false
	}
	for _, it := range items {
		if it.AbsPath == path {
			return it, true
		}
	}
	return assets.Asset{}, false
}

// EvaluateOptions configures a single LifeEngine.Evaluate call.
type EvaluateOptions struct {
	UserText                 string
	RecordSend               bool
	DeferSend                bool
	ExplicitMediaRequest     bool
	ForceNewPlace            bool
	ForceNewPose             bool
	PreferChibi              bool
	PreferGIF                bool
	SceneHint                string
	OutfitHint               string
	Occasion                 string
	SoftGIF                  bool
	Mode                     string
	AllowSceneOutfitFallback bool
	PendingBlocked           bool
	NowDT                    *time.Time
	NowTS                    *float64
	WaitInflight             func(mode, timeSlot, sceneTag, outfit string) (inflight bool, ready bool)
	ReloadAssets             func() []assets.Asset
}

// Evaluate performs pure visual retrieval / try-on selection with no life-state writing.
func (e *LifeEngine) Evaluate(opts EvaluateOptions) map[string]any {
	text := strings.TrimSpace(opts.UserText)
	textLow := strings.ToLower(text)
	now := e.now(opts.NowDT)
	ts := float64(now.UnixNano()) / 1e9
	if opts.NowTS != nil {
		ts = *opts.NowTS
	}
	todayStr := now.Format("2006-01-02")

	sceneHint := strings.TrimSpace(opts.SceneHint)
	if sceneHint != "" {
		sceneHint = taxonomy.NormalizeSceneTag(sceneHint)
	}
	outfitHint := strings.TrimSpace(opts.OutfitHint)
	occasion := strings.TrimSpace(opts.Occasion)

	reqMode := strings.TrimSpace(opts.Mode)
	mode := reqMode
	if mode == "" {
		mode = wardrobe.Detect(text)
	}
	if mode == "" {
		mode = "daily"
	}

	// Legacy life-simulation modes are recognizable no-ops: no state reads/writes, no media, no prompt.
	if mode == "context" || mode == "wear" {
		return removedModeResult(mode)
	}

	// Explicit refusal takes precedence over resend, try-on, and daily selection.
	if IsMediaDeclineRequest(text) {
		return mediaDeclinedResult(mode)
	}

	items := e.loadAssets()
	st := e.loadState(todayStr)

	// Availability-only inquiry returns filtered material facts and never reserves or sends media.
	if IsPhotoAvailabilityInquiry(text) {
		pg := e.validPhotoGroup(st, ts)
		requestedScene, requestedOutfit, outfitUnavailable := e.resolveVisualConditions(items, pg, text, sceneHint, outfitHint, mode)
		explicitGIF, explicitStatic := naturalMediaTypeFlags(text)
		wantGIF := opts.PreferGIF || explicitGIF
		wantStatic := !wantGIF && explicitStatic
		count := e.countAvailablePhotos(items, mode, requestedScene, requestedOutfit, outfitUnavailable, wantGIF, wantStatic)
		return photoInquiryResult(mode, count)
	}

	evalTryOn := func(resendFlag bool, sceneCondition, hintOverride string) map[string]any {
		tryOnHint := outfitHint
		if hintOverride != "" {
			tryOnHint = hintOverride
		}
		res := wardrobe.Evaluate(
			st, items, "", "try_on", tryOnHint, text, ts,
			wardrobe.EvalConfig{
				TryOnMinutes:       e.Config.TryOnMinutes,
				TryOnLimit:         e.Config.TryOnLimit,
				DefaultCharacterID: e.Config.DefaultCharacterID,
			},
			opts.RecordSend, resendFlag, occasion, sceneCondition, e.Config.CharacterID, e.RNG,
		)
		if toBool(res["should_send_image"]) && opts.RecordSend && !opts.DeferSend && !resendFlag {
			wardrobe.RecordPreview(st, ts, toString(res["outfit_id"]), toString(res["media_path"]), float64(e.Config.TryOnMinutes*60))
			e.saveState(st)
		}
		if !opts.RecordSend && toBool(res["should_send_image"]) {
			res["should_send_image"] = false
			res["media_path"] = nil
		}
		return res
	}

	if mode == "wardrobe" {
		return wardrobe.Evaluate(
			st, items, "", "wardrobe", outfitHint, text, ts,
			wardrobe.EvalConfig{
				TryOnMinutes:       e.Config.TryOnMinutes,
				TryOnLimit:         e.Config.TryOnLimit,
				DefaultCharacterID: e.Config.DefaultCharacterID,
			},
			false, false, occasion, sceneHint, e.Config.CharacterID, e.RNG,
		)
	}

	resend := hasResendDirective(text)
	explicitMedia := opts.ExplicitMediaRequest || IsExplicitMediaRequest(text)
	explicitGIF, explicitStatic := naturalMediaTypeFlags(text)
	wantGIF := opts.PreferGIF || explicitGIF
	wantStatic := !wantGIF && explicitStatic && !opts.SoftGIF
	pgCandidate := e.validPhotoGroup(st, ts)
	followUpIntent := wantMoreRe.MatchString(text) || followUpPhotoRe.MatchString(textLow) ||
		opts.ForceNewPose || changePoseRe.MatchString(text)
	// Requests carrying user text are classified consistently before mode dispatch.
	// Mode and hints only constrain selection; they must never turn refusal, a pure
	// inquiry, ordinary chat or a photo comment into a media reservation.
	if text != "" {
		textTryOnRequest := mode == "try_on" && isTryOnRequestText(text)
		visualTextIntent := resend || explicitMedia || opts.ForceNewPlace || opts.ForceNewPose ||
			textTryOnRequest || (followUpIntent && pgCandidate != nil)
		if !visualTextIntent {
			return noVisualRequestResult(mode)
		}
	}

	if opts.PendingBlocked {
		return deliveryPendingResult(mode)
	}

	if resend {
		if toString(st["last_mode"]) == "try_on" {
			// Apply an explicit media-type requirement to the confirmed original itself;
			// a mismatch must miss instead of falling back to another preview or daily media.
			if wantGIF || wantStatic {
				original, found := findAssetByPath(items, lastFittingPath(st))
				typeOK := found && ((wantGIF && assets.IsGIF(original)) || (wantStatic && !assets.IsGIF(original)))
				if !typeOK {
					return resendTypeUnavailableResult("try_on")
				}
			}
			return evalTryOn(true, "", "")
		}
		return e.resendDaily(st, items, opts, mode)
	}

	if mode == "try_on" {
		requestedScene := sceneHint
		if requestedScene == "" {
			requestedScene = inferRequestedSceneFromText(text, items, "try_on")
		}
		// Try-on previews only exist as static images; an explicit GIF condition cannot be
		// satisfied and must miss instead of falling back to a static preview or daily GIF.
		if explicitGIF || opts.PreferGIF {
			return unavailableResult(mode, "scene_unavailable", requestedScene, "", 0, e.Config.TryOnLimit, nil)
		}
		return evalTryOn(false, requestedScene, "")
	}

	visualRequest := explicitMedia || opts.ForceNewPlace || opts.ForceNewPose ||
		reqMode == "scene" || (followUpIntent && pgCandidate != nil)
	if !visualRequest {
		return noVisualRequestResult(mode)
	}

	dailyPool := filterDailyPool(items)

	// Resolve strict visual conditions before checking the daily pool so a mirror
	// preview hit stays independent of unrelated daily material.
	requestedScene, requestedOutfit, outfitUnavailable := e.resolveVisualConditions(items, pgCandidate, text, sceneHint, outfitHint, mode)
	if outfitUnavailable {
		return unavailableResult(mode, "outfit_unavailable", requestedScene, "", 0, e.effectiveWindowLimit(st, todayStr), nil)
	}

	// Quota / cooldown checks return verifiable facts only; never write state.
	window, _ := st["photo_window"].(map[string]any)
	used := 0
	windowEnd := 0.0
	if window != nil && toFloat(window["end"]) > ts {
		used = toInt(window["count"], 0)
		windowEnd = toFloat(window["end"])
	}
	windowLimit := e.effectiveWindowLimit(st, todayStr)
	if opts.RecordSend {
		if remain := e.cooldownRemaining(st, now); remain > 0 {
			rem := windowLimit - used
			if rem < 0 {
				rem = 0
			}
			return cooldownResult(mode, remain, rem)
		}
	}
	if used >= windowLimit {
		retryAfter := 0
		if windowEnd > ts {
			retryAfter = int(math.Ceil(windowEnd - ts))
		}
		return photoLimitResult(mode, used, windowLimit, retryAfter)
	}

	// Mirror request handling: use mirror daily material or fall back to try-on preview if present;
	// never silently drop the mirror condition.
	if requestedScene == "mirror" {
		hasDailyMirror := false
		for _, it := range dailyPool {
			if normalizeAssetScene(it) == "mirror" && (requestedOutfit == "" || it.Outfit == requestedOutfit) {
				hasDailyMirror = true
				break
			}
		}
		if !hasDailyMirror {
			hasPreviewMirror := false
			for _, x := range items {
				if wardrobe.IsPreview(x) && !assets.IsEventAsset(x) && x.MediaType == "image" && normalizeAssetScene(x) == "mirror" {
					if requestedOutfit == "" || x.Outfit == requestedOutfit {
						hasPreviewMirror = true
						break
					}
				}
			}
			if hasPreviewMirror {
				return evalTryOn(false, "mirror", requestedOutfit)
			}
			return unavailableResult(mode, "scene_unavailable", "mirror", requestedOutfit, used, windowLimit, nil)
		}
	}

	if len(dailyPool) == 0 {
		return noAssetResult(mode)
	}

	// Explicit same-group follow-up: continue only visual photo conditions, never character state.
	pg := pgCandidate
	isFollowUp := pg != nil && !opts.ForceNewPlace && (wantMoreRe.MatchString(text) ||
		followUpPhotoRe.MatchString(textLow) ||
		opts.ForceNewPose ||
		changePoseRe.MatchString(text))
	if isFollowUp {
		if requestedScene != "" && requestedScene != toString(pg["scene_tag"]) {
			isFollowUp = false
		}
		if requestedOutfit != "" && requestedOutfit != toString(pg["outfit"]) {
			isFollowUp = false
		}
	}
	if isFollowUp {
		var anchor assets.Asset
		anchorFound := false
		pgPath := toString(pg["media_path"])
		for _, it := range dailyPool {
			if it.AbsPath == pgPath {
				anchor = it
				anchorFound = true
				break
			}
		}
		if anchorFound {
			companion := assets.PickCompanionPhoto(dailyPool, anchor, photoGroupSentPaths(pg), toStringSlice(st["recent_paths"]), e.RNG)
			if companion == nil {
				extra := map[string]any{
					"scene_tag": toString(pg["scene_tag"]),
					"outfit_id": toString(pg["outfit"]),
					"room":      toString(pg["room"]),
					"time_slot": toString(pg["time_slot"]),
				}
				return unavailableResult("daily", "no_second", toString(pg["scene_tag"]), toString(pg["outfit"]), used, windowLimit, extra)
			}
			return e.buildDailySuccess(*companion, st, opts, now, ts, dailyPool)
		}
	}

	// New selection with strict scene / outfit conditions.
	pool := dailyPool
	if requestedScene != "" {
		var filtered []assets.Asset
		for _, it := range pool {
			if normalizeAssetScene(it) == requestedScene {
				filtered = append(filtered, it)
			}
		}
		pool = filtered
	}
	if requestedOutfit != "" {
		var filtered []assets.Asset
		for _, it := range pool {
			if it.Outfit == requestedOutfit {
				filtered = append(filtered, it)
			}
		}
		pool = filtered
	}
	if len(pool) == 0 {
		reason := "scene_unavailable"
		if requestedOutfit != "" {
			outfitExists := false
			for _, it := range dailyPool {
				if it.Outfit == requestedOutfit {
					outfitExists = true
					break
				}
			}
			if !outfitExists {
				reason = "outfit_unavailable"
			} else if requestedScene == "" {
				reason = "outfit_unavailable"
			}
		}
		if requestedScene == "" && requestedOutfit == "" {
			reason = "no_asset"
		}
		return unavailableResult(mode, reason, requestedScene, requestedOutfit, used, windowLimit, nil)
	}

	var keywordHits []assets.Asset
	for _, it := range pool {
		if assets.MatchesAssetKeywords(it, textLow) {
			keywordHits = append(keywordHits, it)
		}
	}
	if len(keywordHits) > 0 {
		pool = keywordHits
	}

	if wantStatic && !opts.PreferGIF && !opts.SoftGIF && !opts.PreferChibi {
		var staticOnly []assets.Asset
		for _, it := range pool {
			if !assets.IsGIF(it) {
				staticOnly = append(staticOnly, it)
			}
		}
		if len(staticOnly) == 0 {
			return unavailableResult(mode, "scene_unavailable", requestedScene, requestedOutfit, used, windowLimit, nil)
		}
		pool = staticOnly
	}
	if explicitGIF && !opts.SoftGIF && !opts.PreferChibi {
		var explicitGIFs []assets.Asset
		for _, it := range pool {
			if assets.IsGIF(it) {
				explicitGIFs = append(explicitGIFs, it)
			}
		}
		if len(explicitGIFs) == 0 {
			return unavailableResult(mode, "scene_unavailable", requestedScene, requestedOutfit, used, windowLimit, nil)
		}
		pool = explicitGIFs
	} else if opts.PreferGIF || opts.SoftGIF {
		var gifs []assets.Asset
		for _, it := range pool {
			if assets.IsGIF(it) {
				gifs = append(gifs, it)
			}
		}
		if len(gifs) > 0 {
			pool = gifs
		}
	} else if !opts.PreferChibi {
		var nonGIF []assets.Asset
		for _, it := range pool {
			if !assets.IsGIF(it) {
				nonGIF = append(nonGIF, it)
			}
		}
		if len(nonGIF) > 0 {
			pool = nonGIF
		}
	}
	if opts.PreferChibi {
		var chibi []assets.Asset
		for _, it := range pool {
			if assets.IsChibi(it) {
				chibi = append(chibi, it)
			}
		}
		if len(chibi) > 0 {
			pool = chibi
		}
	}
	if opts.ForceNewPlace && pg != nil {
		lastRoom := toString(pg["room"])
		if lastRoom != "" {
			var diff []assets.Asset
			for _, it := range pool {
				if it.Room != lastRoom {
					diff = append(diff, it)
				}
			}
			if len(diff) > 0 {
				pool = diff
			}
		}
	}
	if pg != nil {
		lastPath := toString(pg["media_path"])
		if lastPath != "" {
			var without []assets.Asset
			for _, it := range pool {
				if it.AbsPath != lastPath {
					without = append(without, it)
				}
			}
			if len(without) > 0 {
				pool = without
			}
		}
	}
	recent := toStringSlice(st["recent_paths"])
	var fresh []assets.Asset
	for _, it := range pool {
		if !stringSliceContains(recent, it.AbsPath) {
			fresh = append(fresh, it)
		}
	}
	if len(fresh) > 0 {
		pool = fresh
	}
	recentScenes := toStringSlice(st["recent_scene_tags"])
	if len(recentScenes) > 2 {
		recentScenes = recentScenes[len(recentScenes)-2:]
	}
	if len(recentScenes) > 0 && len(pool) > 1 {
		var unseen []assets.Asset
		for _, it := range pool {
			if !stringSliceContains(recentScenes, normalizeAssetScene(it)) {
				unseen = append(unseen, it)
			}
		}
		if len(unseen) > 0 {
			pool = unseen
		}
	}
	chosen := pool[0]
	if len(pool) > 1 {
		chosen = pool[e.randIntn(len(pool))]
	}
	return e.buildDailySuccess(chosen, st, opts, now, ts, dailyPool)
}

func filterDailyPool(items []assets.Asset) []assets.Asset {
	var out []assets.Asset
	for _, it := range items {
		if wardrobe.IsPreview(it) || it.Mode == "try_on" || it.Mode == "reference" ||
			it.OutfitType == "try_on_only" || assets.IsEventAsset(it) {
			continue
		}
		out = append(out, it)
	}
	return out
}

func (e *LifeEngine) buildDailySuccess(chosen assets.Asset, st map[string]any, opts EvaluateOptions, now time.Time, ts float64, dailyPool []assets.Asset) map[string]any {
	res := baseVisualResult()
	res["mode"] = "daily"
	res["resend"] = false
	res["is_sticky"] = false
	res["media_type"] = chosen.MediaType
	res["item_id"] = chosen.ID
	res["room"] = chosen.Room
	res["time_slot"] = chosen.TimeSlot
	res["outfit_id"] = chosen.Outfit
	res["scene_tag"] = normalizeAssetScene(chosen)
	res["activity"] = chosen.Activity
	res["active_event"] = nil
	res["prompt_context"] = ""
	res["daily_outfit"] = ""
	res["changes_daily_outfit"] = false
	canSend := opts.RecordSend
	if canSend {
		res["should_send_image"] = true
		res["media_path"] = chosen.AbsPath
		res["message"] = "已选择照片。"
		if !opts.DeferSend {
			e.recordSentMedia(st, now, chosen, ts, ts)
			e.saveState(st)
		}
	} else {
		res["should_send_image"] = false
		res["media_path"] = nil
		res["reason"] = "media_not_allowed"
		res["message"] = "未允许预留或发送照片。"
	}
	return res
}

func (e *LifeEngine) resendDaily(st map[string]any, items []assets.Asset, opts EvaluateOptions, mode string) map[string]any {
	if opts.PendingBlocked {
		return deliveryPendingResult(mode)
	}
	lastPath := ""
	if pg, ok := st["photo_group"].(map[string]any); ok && pg != nil {
		lastPath = toString(pg["media_path"])
	}
	if lastPath == "" {
		recent := toStringSlice(st["recent_paths"])
		if len(recent) > 0 {
			lastPath = recent[len(recent)-1]
		}
	}
	if lastPath == "" {
		return resendUnavailableResult(mode)
	}
	var chosen assets.Asset
	found := false
	for _, it := range filterDailyPool(items) {
		if it.AbsPath == lastPath {
			chosen = it
			found = true
			break
		}
	}
	if !found {
		return resendUnavailableResult(mode)
	}
	wantGIF, wantStatic := requestedMediaTypeConstraint(opts.UserText, opts)
	if (wantGIF && !assets.IsGIF(chosen)) || (wantStatic && assets.IsGIF(chosen)) {
		return resendTypeUnavailableResult(mode)
	}
	res := baseVisualResult()
	res["mode"] = "daily"
	res["resend"] = true
	res["is_sticky"] = false
	res["media_type"] = chosen.MediaType
	res["item_id"] = chosen.ID
	res["room"] = chosen.Room
	res["time_slot"] = chosen.TimeSlot
	res["outfit_id"] = chosen.Outfit
	res["scene_tag"] = normalizeAssetScene(chosen)
	res["activity"] = chosen.Activity
	res["active_event"] = nil
	res["prompt_context"] = ""
	res["daily_outfit"] = ""
	res["message"] = "已选择上一张照片用于重发。"
	if opts.RecordSend {
		res["should_send_image"] = true
		res["media_path"] = chosen.AbsPath
	} else {
		res["should_send_image"] = false
		res["media_path"] = nil
		res["reason"] = "media_not_allowed"
		res["message"] = "未允许预留或发送照片。"
	}
	return res
}

func toBool(v any) bool {
	switch b := v.(type) {
	case bool:
		return b
	case string:
		return strings.EqualFold(strings.TrimSpace(b), "true")
	case float64:
		return b != 0
	case int:
		return b != 0
	case int64:
		return b != 0
	default:
		return false
	}
}

func toInt(v any, fallback int) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case float64:
		return int(n)
	case json.Number:
		if i, err := n.Int64(); err == nil {
			return int(i)
		}
	case string:
		var i int
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%d", &i); err == nil {
			return i
		}
	}
	return fallback
}

func toFloat(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case float32:
		return float64(n)
	case int:
		return float64(n)
	case int64:
		return float64(n)
	case json.Number:
		if f, err := n.Float64(); err == nil {
			return f
		}
	case string:
		var f float64
		if _, err := fmt.Sscanf(strings.TrimSpace(n), "%f", &f); err == nil {
			return f
		}
	}
	return 0
}

func toString(v any) string {
	switch s := v.(type) {
	case string:
		return s
	case fmt.Stringer:
		return s.String()
	case json.Number:
		return s.String()
	case float64:
		if s == math.Trunc(s) {
			return fmt.Sprintf("%.0f", s)
		}
		return fmt.Sprintf("%v", s)
	case int:
		return fmt.Sprintf("%d", s)
	case int64:
		return fmt.Sprintf("%d", s)
	default:
		return ""
	}
}

func toStringSlice(v any) []string {
	switch arr := v.(type) {
	case []string:
		return append([]string(nil), arr...)
	case []any:
		out := make([]string, 0, len(arr))
		for _, item := range arr {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return []string{}
	}
}

func containsStr(list []string, target string) bool {
	for _, item := range list {
		if item == target {
			return true
		}
	}
	return false
}
