package device

import (
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

var sdkANSI = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

func parseSDKImages(output []byte, abi string) []SystemImage {
	images := []SystemImage{}
	for _, line := range strings.Split(sdkANSI.ReplaceAllString(string(output), ""), "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 3 {
			continue
		}
		if image, ok := parseImage(strings.TrimSpace(fields[0]), strings.TrimSpace(fields[2]), strings.TrimSpace(fields[1]), false, abi); ok {
			images = append(images, image)
		}
	}
	return images
}

func (m *Manager) loadRemoteImages(ctx context.Context, images map[string]SystemImage) error {
	status := m.SDKStatus()
	if m.sdkTool("sdkmanager") == "" || !status.Java {
		return failure(503, "请先准备 Android 命令行工具与 JDK，再获取官方下载镜像")
	}
	merge := func(items []SystemImage) int {
		compatible := 0
		for _, image := range items {
			if image.Compatible {
				compatible++
			}
			if old, ok := images[image.ID]; !ok || !old.Installed {
				images[image.ID] = image
			}
		}
		return compatible
	}
	commandCtx, cancel := context.WithTimeout(ctx, 40*time.Second)
	out, commandErr := m.sdkCommand(commandCtx, "sdkmanager", []string{"--sdk_root=" + m.sdkRoot(), "--list", "--channel=0"}, "", nil, "获取系统镜像目录")
	cancel()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	warning := strings.ToLower(string(out))
	failedCatalog := strings.Contains(warning, "failed to") || strings.Contains(warning, "could not fetch") || strings.Contains(warning, "sslhandshakeexception") || strings.Contains(warning, "warning: this version only")
	if commandErr == nil && !failedCatalog && merge(parseSDKImages(out, status.ABI)) > 0 {
		return nil
	}
	// sdkmanager can exit 0 with only repository/network warnings. Query the
	// same Google repositories directly before treating an empty list as valid.
	client := m.options.ImageCatalogClient
	if client == nil {
		client = sdkHTTPClient()
	}
	errors := []string{}
	compatible := 0
	for _, repository := range []string{"google_apis", "google_apis_playstore", "android"} {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		requestCtx, stop := context.WithTimeout(ctx, 8*time.Second)
		items, err := officialImageCatalog(requestCtx, client, repository, status.ABI)
		stop()
		if err != nil {
			errors = append(errors, repository+": "+err.Error())
			continue
		}
		compatible += merge(items)
	}
	if compatible > 0 {
		return nil
	}
	detail := diagnostic(out)
	if detail == "" {
		detail = "sdkmanager 没有返回镜像条目"
	}
	if commandErr != nil {
		detail = commandErr.Error() + "；" + detail
	}
	if len(errors) > 0 {
		detail += "；官方目录备用查询：" + strings.Join(errors, "；")
	}
	if runes := []rune(detail); len(runes) > 2800 {
		detail = string(runes[:1000]) + " … " + string(runes[len(runes)-1800:])
	}
	return failure(502, fmt.Sprintf("未能取得适配 %s（%s）的官方系统镜像。SDK：%s。请检查 dl.google.com 的网络/代理与 SDK 日志。详情：%s", status.Host, status.ABI, status.Root, detail))
}

func officialImageCatalog(ctx context.Context, client *http.Client, repository, abi string) ([]SystemImage, error) {
	response, err := officialGet(ctx, client, androidRepository+"sys-img/"+repository+"/sys-img2-3.xml")
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, (8<<20)+1))
	if err != nil {
		return nil, err
	}
	if len(data) > 8<<20 {
		return nil, fmt.Errorf("目录响应过大")
	}
	var document struct {
		Packages []struct {
			Path     string `xml:"path,attr"`
			Name     string `xml:"display-name"`
			Obsolete string `xml:"obsolete,attr"`
			Channel  struct {
				Ref string `xml:"ref,attr"`
			} `xml:"channelRef"`
			Revision struct {
				Major int `xml:"major"`
				Minor int `xml:"minor"`
				Micro int `xml:"micro"`
			} `xml:"revision"`
			Archives []struct {
				Host string `xml:"host-os"`
			} `xml:"archives>archive"`
		} `xml:"remotePackage"`
	}
	if err = xml.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("官方目录不是有效 XML：%w", err)
	}
	images := []SystemImage{}
	host := runtime.GOOS
	if host == "darwin" {
		host = "macosx"
	}
	for _, pkg := range document.Packages {
		if pkg.Obsolete == "true" || (pkg.Channel.Ref != "" && pkg.Channel.Ref != "channel-0") {
			continue
		}
		allowed := len(pkg.Archives) == 0
		for _, archive := range pkg.Archives {
			if archive.Host == "" || archive.Host == host {
				allowed = true
			}
		}
		if !allowed {
			continue
		}
		version := strconv.Itoa(pkg.Revision.Major)
		if pkg.Revision.Minor != 0 || pkg.Revision.Micro != 0 {
			version += fmt.Sprintf(".%d.%d", pkg.Revision.Minor, pkg.Revision.Micro)
		}
		if image, ok := parseImage(pkg.Path, pkg.Name, version, false, abi); ok {
			images = append(images, image)
		}
	}
	if len(images) == 0 {
		return nil, fmt.Errorf("官方 XML 没有可识别的稳定镜像条目")
	}
	return images, nil
}
