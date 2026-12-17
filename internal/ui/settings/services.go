package settings

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo/ui"

	"sotto/internal/config"
	"sotto/internal/design"
	"sotto/internal/keys"
	"sotto/internal/mdict"
	"sotto/internal/ui/shared"
)

func (v *View) renderServices(c *ui.Context, p settingsPalette) {
	v.mu.Lock()
	loaded := v.credentialsLoaded
	credErr := v.credentialErrors[""]
	readingCredentials := v.credentialReads[""]
	loading := !loaded && readingCredentials && credErr == ""
	cfg := v.settings

	var enabledNames, configuredDisabled, keylessDisabled, pending []string
	for _, svc := range cfg.Services.IDs() {
		if !cfg.Services.KnowsService(svc) {
			continue
		}
		if v.serviceOnLocked(svc) {
			enabledNames = append(enabledNames, svc)
			continue
		}
		// Keep available rows together so later enabled rows cannot push them down.
		if loading {
			continue
		}
		keyless := len(credentialFieldsFor(svc)) == 0
		if (!loaded && !keyless && !slices.Contains(v.credentials.Configured, svc)) || v.needsServiceSetupLocked(svc) {
			continue
		}
		if !keyless && !v.hasServiceCredentialsLocked(svc) && loaded {
			pending = append(pending, svc)
		} else if keyless && svc != "magpie" {
			keylessDisabled = append(keylessDisabled, svc)
		} else {
			configuredDisabled = append(configuredDisabled, svc)
		}
	}
	disabledNames := append(configuredDisabled, keylessDisabled...)

	displayEnabled := enabledNames
	if sameServiceSet(enabledNames, v.drag.preview) {
		displayEnabled = v.drag.preview
	} else if len(v.drag.preview) != 0 {
		v.drag.clear()
	}

	var loadUsage, refreshMDict bool
	selected := v.selectedService
	inLeftList := slices.Contains(pending, selected) || slices.Contains(enabledNames, selected) || slices.Contains(disabledNames, selected)
	waitingForCredentials := !loaded && (loading || len(credentialFieldsFor(selected)) != 0)
	keepSelection := waitingForCredentials && cfg.Services.KnowsService(selected)
	if !inLeftList && !keepSelection {
		switch {
		case len(enabledNames) > 0:
			selected = enabledNames[0]
		case len(pending) > 0:
			selected = pending[0]
		case len(disabledNames) > 0:
			selected = disabledNames[0]
		default:
			selected = ""
		}
		v.selectedService = selected
		loadUsage = selected == "deepl" && slices.Contains(v.credentials.Stored, keys.DeeplKey)
		refreshMDict = selected == "dictionary"
	}

	canDelete := v.canDeleteServiceLocked(selected)
	v.mu.Unlock()

	if loadUsage {
		v.loadDeeplUsageAsync()
	}
	if refreshMDict {
		v.RefreshMDictBooks()
	}

	ui.Column(c).Grow(1).FillHeight().Padding(settingsContentPadding).Gap(settingsPageGap).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(10).Children(func() {
			ui.Column(c).Grow(1).MinWidth(0).Gap(settingsHeadingGap).Children(func() {
				settingsTitle(c, p, "翻译服务", settingsPageTitleSize)
				message, color := "启用、排序和自动执行立即生效，其他修改请点击「保存配置」", p.muted
				if credErr != "" {
					message, color = credErr, p.error
				}
				subtitle := settingsDescription(c, message, color).SingleLine().Ellipsis("…")
				if subtitle.Truncated() {
					subtitle.Tooltip(message)
				}
			})
			if credErr != "" {
				p.button(c.Key("retry-credentials"), "重试", readingCredentials, v.RefreshCredentialsAsync)
			}
		})
		ui.Row(c.Key("service-columns")).Grow(1).FillWidth().Gap(14).Children(func() {
			v.renderServicesMasterColumn(c, p, cfg, displayEnabled, pending, disabledNames, loaded, selected, canDelete)
			v.renderServicesDetailColumn(c, p, cfg, selected, loading)
		})
	})
}

func (v *View) renderServicesMasterColumn(c *ui.Context, p settingsPalette, cfg config.Settings, displayEnabled, pending, disabledNames []string, loaded bool, selected string, canDelete bool) {
	selectedTitle := ""
	if selected != "" {
		selectedTitle = shared.ServiceDisplayName(cfg.Services, selected)
	}
	removeLabel := "移除服务"
	if canDelete && selectedTitle != "" {
		removeLabel = "删除" + selectedTitle
	}

	// On work areas narrower than the normal minimum, reserve room for
	// both the service name and the execution switch in the detail header.
	width, _ := c.Size()
	listWidth := min(224, max(172, width-448))
	ui.Column(c).Width(listWidth).Shrink(0).FillHeight().Gap(10).Children(func() {
		ui.Column(c).Grow(1).FillWidth().Radius(design.CardRadius).Background(p.card).Border(1, p.border).Shadow(0, 1, 3, 0, p.cardShadow).Clip().Children(func() {
			ui.Scroll(c.Key("service-list-scroll")).Grow(1).FillWidth().Children(func() {
				ui.Column(c).FillWidth().Padding(8).Gap(settingsSectionGap).Children(func() {
					v.renderLeftEnabledGroup(c, p, cfg, displayEnabled, loaded, selected)
					group := func(label string, names []string) {
						if len(names) == 0 {
							return
						}
						ui.Box(c).FillWidth().Height(1).Background(p.divider)
						v.renderLeftGroupHeader(c, p, label, len(names), "")
						ui.Column(c.Key(label)).FillWidth().Gap(2).Children(func() {
							for _, svc := range names {
								v.renderLeftServiceRow(c.Key("svc:"+svc), p, cfg, svc, false, 0, nil, selected == svc)
							}
						})
					}
					group("待配置", pending)
					group("可启用", disabledNames)
				})
			})
		})

		ui.Row(c).FillWidth().Height(28).AlignItems(ui.Center).Children(func() {
			ui.Row(c.Key("master-actions")).Height(26).Radius(6).Background(p.btnFace).Border(1, p.btnBorder).Shadow(0, 1, 2, 0, p.btnShadow).Clip().Children(func() {
				addBtn := ui.ButtonBase(c.Key("add-service")).
					Label("添加服务").
					Tooltip("添加服务").
					Width(30).
					FillHeight().
					Center().
					Cursor(ui.CursorPointer)
				if addBtn.Hovered() {
					addBtn.Background(p.btnHover)
				}
				addBtn.OnClick(v.openAddService)
				addBtn.Children(func() {
					ui.Icon(c, shared.PlusIcon).Size(12, 12).TextColor(p.fg)
				})

				ui.Box(c).Width(1).FillHeight().Background(p.divider)

				removeBtn := ui.ButtonBase(c.Key("remove-service")).
					Label(removeLabel).
					Tooltip("移除所选服务").
					Disabled(!canDelete).
					Width(30).
					FillHeight().
					Center().
					Cursor(ui.CursorPointer)
				if !canDelete {
					removeBtn.Opacity(0.35)
				} else if removeBtn.Hovered() {
					removeBtn.Background(p.btnHover)
				}
				removeBtn.OnClick(func() { v.promptDeleteService(selected) })
				removeBtn.Children(func() {
					ui.Icon(c, shared.MinusIcon).Size(12, 12).TextColor(p.fg)
				})
			})
		})
	})
}

func (v *View) renderLeftGroupHeader(c *ui.Context, p settingsPalette, title string, count int, hint string) {
	ui.Row(c).FillWidth().Padding(4, 6, 0, 6).AlignItems(ui.Center).Gap(6).Children(func() {
		settingsTitle(c, p, title, settingsSectionTitleSize).SingleLine()
		ui.Text(c, fmt.Sprintf("· %d", count)).FontSize(12).TextColor(p.muted).SingleLine()
		if hint != "" && count > 0 {
			ui.Spacer(c)
			ui.Text(c, hint).FontSize(11).TextColor(p.muted).SingleLine()
		}
	})
}

func (v *View) renderLeftEnabledGroup(c *ui.Context, p settingsPalette, cfg config.Settings, displayEnabled []string, loaded bool, selected string) {
	title := "已启用"
	if !loaded {
		if len(displayEnabled) == 0 {
			return
		}
		title = "已确认启用"
	}
	v.renderLeftGroupHeader(c, p, title, len(displayEnabled), "拖动排序")
	if len(displayEnabled) == 0 {
		ui.Text(c, "还没有启用的服务，可开启下方服务或点击左下角「+」添加").Padding(6, 6).FontSize(12).LineHeight(1.45).TextColor(p.muted)
		return
	}
	anyDragging := false
	hoveredTarget := ""
	listCol := ui.Column(c.Key("enabled-list")).FillWidth().Gap(2)
	if droppedSvc, ok := ui.Drop[string](listCol); ok && droppedSvc != "" {
		v.mu.Lock()
		v.finishDragLocked()
		v.mu.Unlock()
	}
	listCol.Children(func() {
		for i, svc := range displayEnabled {
			draggingRow, overRow := v.renderLeftServiceRow(c.Key("svc:"+svc), p, cfg, svc, true, i+1, displayEnabled, selected == svc)
			if draggingRow {
				anyDragging = true
			}
			if overRow != "" {
				hoveredTarget = overRow
			}
		}
	})
	v.mu.Lock()
	if hoveredTarget == "" {
		v.drag.target = ""
	}
	if !anyDragging && v.drag.preview != nil {
		v.drag.clear()
	}
	v.mu.Unlock()
}

func (v *View) renderLeftServiceRow(c *ui.Context, p settingsPalette, cfg config.Settings, svc string, enabled bool, position int, displayEnabled []string, isSelected bool) (bool, string) {
	title := shared.ServiceDisplayName(cfg.Services, svc)

	v.mu.Lock()
	credentialError := v.credentialErrors[svc] != ""
	readiness := v.serviceReadinessLocked(svc)
	_, dirty := v.serviceDrafts[svc]
	busy := v.serviceSaving[svc]
	missingBook := svc == "dictionary" && slices.ContainsFunc(v.mdictBooks, func(book mdict.Book) bool { return book.Unavailable })
	toggle := v.serviceToggles[svc]
	if toggle == nil {
		toggle = &ui.Handle{}
		v.serviceToggles[svc] = toggle
	}
	dragAnimating := v.drag.preview != nil
	v.mu.Unlock()

	subHint := ""
	subColor := p.muted
	switch {
	case busy:
		subHint = "正在保存…"
	case dirty:
		subHint, subColor = "有未保存的更改", p.accentText
	case credentialError:
		subHint, subColor = "凭证待确认", p.warning
	case readiness.problem != "":
		subHint = readiness.problem
	case !readiness.ready && !readiness.checking:
		subHint, subColor = "需补全凭证", p.warning
	case missingBook:
		subHint, subColor = "词典需定位", p.warning
	}

	mode := cfg.Services.PromptFor(svc).Mode
	row := ui.ButtonBase(c).Label(shared.ResultTitle(title, mode)).Justify(ui.Start).
		FillWidth().
		MinHeight(34).
		Padding(5, 8).
		Radius(7).
		Border(1, ui.Transparent).
		AlignItems(ui.Center).
		Gap(7).
		Cursor(ui.CursorPointer)
	if isSelected {
		row.Background(p.selectedRow).Border(1, p.selectedBorder).Shadow(0, 1, 2, 0, p.cardShadow)
	} else if row.Hovered() {
		row.Background(p.rowHover)
	}
	if dragAnimating {
		row.Transition(ui.ElementTransition{Duration: design.StateTransition, Ease: ui.EaseOut})
	}
	row.OnClick(func() { v.selectService(svc) })

	dragging := false
	overTarget := ""
	if enabled {
		row.Drag(svc)
		if row.Dragging() {
			dragging = true
			row.Opacity(0.4).Background(p.accentSoft)
		} else {
			if droppedSvc, ok := ui.Drop[string](row); ok && droppedSvc != "" {
				v.mu.Lock()
				v.finishDragLocked()
				v.mu.Unlock()
			}
			if overSvc, over := ui.DragOver[string](row); over && overSvc != "" && overSvc != svc {
				overTarget = svc
				v.mu.Lock()
				_, pointerY, _ := c.Root().PointerPosition()
				_, localY, _ := row.PointerPosition()
				bounds := row.LayoutBounds()
				from, to := slices.Index(displayEnabled, overSvc), slices.Index(displayEnabled, svc)
				crossed := (from > to && localY <= bounds.H/2+2) || (from < to && localY >= bounds.H/2-2)
				moved := pointerY-v.drag.pointerY >= 1 || v.drag.pointerY-pointerY >= 1
				// Layout animation must not swap the same pair back under a still
				// pointer; actual pointer motion can cross it again in either direction.
				if crossed && (v.drag.target != svc || moved) {
					v.drag.target = svc
					v.drag.pointerY = pointerY
					nextPreview := moveSliceItem(displayEnabled, overSvc, svc)
					if !slices.Equal(v.drag.preview, nextPreview) {
						v.drag.preview = nextPreview
						c.AnimationFrame()
					}
				}
				v.mu.Unlock()
			}
		}
	}

	row.Children(func() {
		if enabled {
			grip := ui.Row(c).
				Label("拖动"+title).
				Size(19, 19).
				Radius(5).
				Background(p.badgeBg).
				Center().
				Cursor(ui.CursorPointer).
				Tooltip("拖动排序")
			gripNumColor := p.badgeInk
			if grip.Hovered() {
				grip.Background(p.accentSoft)
				gripNumColor = p.accentText
			}
			grip.Children(func() {
				ui.Text(c, fmt.Sprintf("%d", position)).FontSize(10.5).FontWeight(600).TextColor(gripNumColor)
			})
		}

		ui.Column(c).Grow(1).MinWidth(0).Gap(1).Children(func() {
			weight := 500
			if isSelected {
				weight = 600
			}
			ui.Row(c).FillWidth().AlignItems(ui.Center).Children(func() {
				name := ui.Text(c, title).MinWidth(0).FontSize(13).FontWeight(weight).TextColor(p.fg).SingleLine().Ellipsis("…")
				if name.Truncated() {
					name.Tooltip(title)
				}
				if mode != config.Translate {
					ui.Text(c, " · "+shared.PromptLabel(mode)).Shrink(0).FontSize(12).TextColor(p.muted).SingleLine()
				}
			})
			if subHint != "" {
				ui.Text(c, subHint).FontSize(11).TextColor(subColor).SingleLine().Ellipsis("…")
			}
		})

		showSwitch := enabled || (readiness.ready && !credentialError)
		if !showSwitch {
			return
		}
		v.mu.Lock()
		focus := v.focusService == svc || toggle.Focused(c)
		if focus {
			v.focusService = ""
		}
		v.mu.Unlock()
		if focus {
			toggle.Focus(c)
		}
		on := enabled
		sw := ui.Switch(c, &on).
			Label("启用" + title).
			Bind(toggle).
			Disabled(busy)
		if sw.Changed() {
			v.mu.Lock()
			if on && (v.credentialErrors[svc] != "" || !v.serviceReadinessLocked(svc).ready) {
				v.mu.Unlock()
				return
			}
			v.focusService = svc
			next := v.settings.Clone()
			if item := next.Services.Find(svc); item != nil {
				item.Enabled = on
			}
			v.enqueueSaveLocked(next)
			v.mu.Unlock()
		}
	})
	return dragging, overTarget
}
