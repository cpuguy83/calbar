import AppKit
import Combine
import EventKit
import Foundation
import SwiftUI
import UserNotifications

struct Command: Decodable {
	let type: String
	let state: String?
	let tooltip: String?
	let events: [CalendarEvent]?
	let hiddenEvents: [CalendarEvent]?
	let loading: Bool?
	let stale: Bool?
	let errors: [String]?
	let notification: NotificationPayload?
	let requestID: String?
	let start: String?
	let end: String?
	let calendars: [String]?
}

struct RawCalendarEvent: Encodable {
	let uid: String
	let summary: String
	let description: String?
	let location: String?
	let start: String
	let end: String
	let allDay: Bool
	let organizer: String?
	let calendarName: String?
	let url: String?
	let notifyAt: [String]?
}

struct NotificationPayload: Decodable {
	let id: UInt32
	let summary: String
	let body: String?
	let actions: [NotificationActionPayload]?
	let urgency: String?
}

struct NotificationActionPayload: Decodable {
	let key: String
	let label: String
}

struct CalendarEvent: Codable, Identifiable, Equatable {
	let uid: String
	let summary: String
	let description: String?
	let section: String?
	let timeText: String
	let timePrimary: String?
	let timeSecondary: String?
	let metadata: String?
	let location: String?
	let organizer: String?
	let source: String?
	let meetingURL: String?
	let meetingService: String?
	let meetingID: String?
	let meetingPasscode: String?
	let meetingDialIn: String?
	let meetingPhoneID: String?
	let allDay: Bool?
	let ongoing: Bool?
	let stale: Bool?

	var id: String { uid }
}

struct HelperEvent: Encodable {
	let type: String
	let url: String?
	let uid: String?
	let notificationID: UInt32?
	let actionKey: String?
	let requestID: String?
	let events: [RawCalendarEvent]?
	let error: String?

	init(
		type: String,
		url: String? = nil,
		uid: String? = nil,
		notificationID: UInt32? = nil,
		actionKey: String? = nil,
		requestID: String? = nil,
		events: [RawCalendarEvent]? = nil,
		error: String? = nil
	) {
		self.type = type
		self.url = url
		self.uid = uid
		self.notificationID = notificationID
		self.actionKey = actionKey
		self.requestID = requestID
		self.events = events
		self.error = error
	}
}

enum PopoverRoute: Equatable {
	case list
	case details(CalendarEvent)
	case hidden
	case syncErrors
}

final class CalendarModel: ObservableObject {
	@Published var events: [CalendarEvent] = []
	@Published var loading = false
	@Published var stale = false
	@Published var errors: [String] = []
	@Published var searchText = ""
	@Published var searchFocusRequest = 0
	@Published var route: PopoverRoute = .list
	@Published var hiddenEvents: [CalendarEvent] = []
	@Published var copiedConfigPath = false
	@Published var allDayExpanded = false

	var onOpenURL: ((String) -> Void)?
	var onSync: (() -> Void)?
	var onHide: ((String) -> Void)?
	var onUnhide: ((String) -> Void)?
	var onCopyConfigPath: (() -> Void)?
	var onQuit: (() -> Void)?

	var statusText: String {
		if loading {
			return "Syncing…"
		}
		if stale {
			return "May be stale"
		}
		if events.isEmpty {
			return "No upcoming events"
		}
		return events.count == 1 ? "1 upcoming" : "\(events.count) upcoming"
	}

	var filteredEvents: [CalendarEvent] {
		let query = searchText.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
		guard !query.isEmpty else { return events }
		return events.filter { event in
			event.summary.lowercased().contains(query)
				|| (event.description ?? "").lowercased().contains(query)
				|| (event.cleanLocation ?? "").lowercased().contains(query)
				|| (event.organizer ?? "").lowercased().contains(query)
				|| (event.source ?? "").lowercased().contains(query)
		}
	}

	func requestSearchFocus() {
		searchFocusRequest += 1
	}

	func updateEvents(_ events: [CalendarEvent]) {
		self.events = events
		if case .details(let selected) = route {
			if let updated = events.first(where: { $0.id == selected.id }) {
				route = .details(updated)
			} else {
				route = .list
			}
		}
	}

	func updateHiddenEvents(_ events: [CalendarEvent]) {
		hiddenEvents = events
		if route == .hidden && events.isEmpty {
			route = .list
		}
	}

	func showDetails(_ event: CalendarEvent) {
		route = .details(event)
	}

	func showHiddenEvents() {
		route = .hidden
	}

	func showSyncErrors() {
		route = .syncErrors
	}

	func popToList() {
		route = .list
	}

	func resetNavigation() {
		route = .list
		allDayExpanded = false
	}

	func updateLoading(_ loading: Bool) {
		self.loading = loading
	}

	func updateStale(_ stale: Bool) {
		self.stale = stale
	}

	func updateErrors(_ errors: [String]) {
		self.errors = errors
		if route == .syncErrors && errors.isEmpty {
			route = .list
		}
	}

	func triggerCopyConfigPath() {
		onCopyConfigPath?()
		copiedConfigPath = true
		DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) { [weak self] in
			self?.copiedConfigPath = false
		}
	}
}

private struct EventGroup: Identifiable {
	let id: String
	let title: String
	var events: [CalendarEvent]
}

private struct SubtleButton: View {
	let title: String
	let systemImage: String
	var role: ButtonRole? = nil
	var tint: Color? = nil
	let action: () -> Void

	@State private var isHovered = false

	private var foreground: Color {
		if let tint { return tint }
		if role == .destructive { return .red }
		return isHovered ? .primary : .secondary
	}

	var body: some View {
		Button(action: action) {
			Label(title, systemImage: systemImage)
				.font(.callout.weight(.medium))
				.foregroundStyle(foreground)
				.padding(.horizontal, 8)
				.padding(.vertical, 5)
				.background(
					RoundedRectangle(cornerRadius: 8, style: .continuous)
						.fill(Color.primary.opacity(isHovered ? 0.08 : 0))
				)
				.contentShape(RoundedRectangle(cornerRadius: 8, style: .continuous))
		}
		.buttonStyle(.plain)
		.onHover { hovering in
			withAnimation(.easeOut(duration: 0.12)) {
				isHovered = hovering
			}
		}
	}
}

private struct SubtleIconButton: View {
	let systemImage: String
	let helpText: String
	var isLoading = false
	let action: () -> Void

	@State private var isHovered = false

	var body: some View {
		Button(action: action) {
			Group {
				if isLoading {
					ProgressView()
						.controlSize(.small)
				} else {
					Image(systemName: systemImage)
						.font(.system(size: 13, weight: .semibold))
						.foregroundStyle(isHovered ? .primary : .secondary)
				}
			}
			.frame(width: 28, height: 28)
			.background(
				Circle()
					.fill(Color.primary.opacity(isHovered ? 0.09 : 0))
			)
			.contentShape(Circle())
		}
		.buttonStyle(.plain)
		.help(helpText)
		.onHover { hovering in
			withAnimation(.easeOut(duration: 0.12)) {
				isHovered = hovering
			}
		}
	}
}

private struct JoinPillButton: View {
	let title: String
	let prominent: Bool
	let action: () -> Void

	@State private var isHovered = false

	var body: some View {
		Button(action: action) {
			Text(title)
				.font(.caption.weight(.semibold))
				.foregroundStyle(prominent ? Color.white : Color.accentColor)
				.padding(.horizontal, 11)
				.padding(.vertical, 4)
				.background(
					Capsule()
						.fill(
							prominent
								? Color.accentColor.opacity(isHovered ? 1.0 : 0.9)
								: Color.accentColor.opacity(isHovered ? 0.18 : 0.11)
						)
				)
				.contentShape(Capsule())
		}
		.buttonStyle(.plain)
		.onHover { hovering in
			withAnimation(.easeOut(duration: 0.12)) {
				isHovered = hovering
			}
		}
	}
}

private struct Hairline: View {
	var body: some View {
		Rectangle()
			.fill(Color.primary.opacity(0.08))
			.frame(height: 0.5)
	}
}

private struct CalendarPopoverView: View {
	@ObservedObject var model: CalendarModel

	private var timedEvents: [CalendarEvent] {
		model.filteredEvents.filter { $0.allDay != true }
	}

	private var allDayEvents: [CalendarEvent] {
		model.filteredEvents
			.filter { $0.allDay == true }
			.sorted { lhs, rhs in lhs.summary.localizedCaseInsensitiveCompare(rhs.summary) == .orderedAscending }
	}

	private var timedGroups: [EventGroup] {
		var result: [EventGroup] = []
		for event in timedEvents {
			let title = event.sectionTitle
			if let last = result.indices.last, result[last].title == title {
				result[last].events.append(event)
			} else {
				result.append(EventGroup(id: "\(result.count)-\(title)", title: title, events: [event]))
			}
		}
		return result
	}

	var body: some View {
		ZStack {
			switch model.route {
			case .list:
				listView
					.transition(.move(edge: .leading).combined(with: .opacity))
			case .details(let event):
				EventDetailView(
					event: event,
					onBack: { model.popToList() },
					onOpenURL: { model.onOpenURL?($0) },
					onHide: { uid in
						model.onHide?(uid)
						model.popToList()
					}
				)
				.transition(.move(edge: .trailing).combined(with: .opacity))
			case .hidden:
				HiddenEventsView(
					events: model.hiddenEvents,
					onBack: { model.popToList() },
					onUnhide: { uid in
						model.onUnhide?(uid)
					}
				)
				.transition(.move(edge: .trailing).combined(with: .opacity))
			case .syncErrors:
				SyncErrorsView(
					errors: model.errors,
					loading: model.loading,
					onBack: { model.popToList() },
					onRetrySync: { model.onSync?() }
				)
				.transition(.move(edge: .trailing).combined(with: .opacity))
			}
		}
		.animation(.easeInOut(duration: 0.2), value: model.route)
		.frame(width: 400, height: 560)
	}

	private var listView: some View {
		VStack(spacing: 0) {
			header
			searchBar
				.padding(.horizontal, 14)
				.padding(.bottom, 10)
			Hairline()
			timedContent
				.frame(maxWidth: .infinity, maxHeight: .infinity)
			if !allDayEvents.isEmpty {
				Hairline()
				allDaySection
			}
			Hairline()
			footer
		}
	}

	private var header: some View {
		HStack(spacing: 8) {
			VStack(alignment: .leading, spacing: 1) {
				Text("CalBar")
					.font(.headline)
				Text(model.statusText)
					.font(.caption)
					.foregroundStyle(model.stale ? Color.orange : Color.secondary)
					.lineLimit(1)
			}

			Spacer(minLength: 8)

			if !model.errors.isEmpty {
				Button {
					model.showSyncErrors()
				} label: {
					HStack(spacing: 4) {
						Image(systemName: "exclamationmark.triangle.fill")
							.font(.caption2.weight(.semibold))
						Text(model.errors.count == 1 ? "1 Error" : "\(model.errors.count) Errors")
							.font(.caption.weight(.semibold))
					}
					.foregroundStyle(.red)
					.padding(.horizontal, 9)
					.padding(.vertical, 4)
					.background(Capsule().fill(Color.red.opacity(0.14)))
				}
				.buttonStyle(.plain)
				.help("View sync errors")
			}

			SubtleIconButton(
				systemImage: "arrow.clockwise",
				helpText: "Sync calendars (⌘R)",
				isLoading: model.loading
			) {
				model.onSync?()
			}
			.keyboardShortcut("r", modifiers: .command)
		}
		.padding(.horizontal, 16)
		.padding(.top, 14)
		.padding(.bottom, 10)
	}

	private var searchBar: some View {
		HStack(spacing: 7) {
			Image(systemName: "magnifyingglass")
				.font(.system(size: 12, weight: .medium))
				.foregroundStyle(.secondary)
			BorderlessSearchField(text: $model.searchText, focusRequest: $model.searchFocusRequest)
				.frame(height: 18)
			if !model.searchText.isEmpty {
				Button {
					model.searchText = ""
				} label: {
					Image(systemName: "xmark.circle.fill")
						.font(.system(size: 12))
						.foregroundStyle(.secondary)
				}
				.buttonStyle(.plain)
				.help("Clear search")
			}
		}
		.padding(.horizontal, 10)
		.padding(.vertical, 6)
		.background(
			RoundedRectangle(cornerRadius: 10, style: .continuous)
				.fill(Color.primary.opacity(0.06))
		)
	}

	@ViewBuilder
	private var timedContent: some View {
		if timedGroups.isEmpty && allDayEvents.isEmpty {
			let searching = !model.searchText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
			ContentUnavailableView(
				searching ? "No Matching Events" : "No Upcoming Events",
				systemImage: searching ? "magnifyingglass" : "calendar",
				description: Text(searching ? "Try a different event, location, or calendar name." : "Synced calendar events will appear here.")
			)
		} else if timedGroups.isEmpty {
			ContentUnavailableView(
				"No Timed Events",
				systemImage: "sun.max",
				description: Text("All-day events are shown below.")
			)
		} else {
			ScrollView {
				LazyVStack(alignment: .leading, spacing: 0) {
					ForEach(timedGroups) { group in
						sectionHeader(group.title)
						ForEach(Array(group.events.enumerated()), id: \.element.id) { index, event in
							EventRow(
								event: event,
								onOpenURL: { model.onOpenURL?($0) },
								onHide: { model.onHide?($0) },
								onShowDetails: { model.showDetails(event) }
							)
							if index < group.events.count - 1 {
								Hairline().padding(.leading, 86).padding(.trailing, 16)
							}
						}
					}
				}
				.padding(.vertical, 6)
			}
			.scrollEdgeEffectStyle(.soft, for: [.top, .bottom])
		}
	}

	private var isAllDayExpanded: Bool {
		let searching = !model.searchText.trimmingCharacters(in: .whitespacesAndNewlines).isEmpty
		return model.allDayExpanded || searching || timedGroups.isEmpty
	}

	private var allDayPreview: String {
		allDayEvents.map(\.summary).filter { !$0.isEmpty }.joined(separator: ", ")
	}

	private var allDaySection: some View {
		VStack(alignment: .leading, spacing: 0) {
			AllDayToggleBar(
				count: allDayEvents.count,
				preview: allDayPreview,
				expanded: isAllDayExpanded
			) {
				withAnimation(.easeInOut(duration: 0.16)) {
					model.allDayExpanded.toggle()
				}
			}

			if isAllDayExpanded {
				ScrollView {
					LazyVStack(alignment: .leading, spacing: 0) {
						ForEach(Array(allDayEvents.enumerated()), id: \.element.id) { index, event in
							AllDayRow(
								event: event,
								onOpenURL: { model.onOpenURL?($0) },
								onHide: { model.onHide?(event.uid) },
								onShowDetails: { model.showDetails(event) }
							)
							if index < allDayEvents.count - 1 {
								Hairline().padding(.horizontal, 16)
							}
						}
					}
					.padding(.bottom, 4)
				}
				.frame(height: min(CGFloat(allDayEvents.count) * 29 + 4, 118))
				.transition(.opacity)
			}
		}
		.background(Color.primary.opacity(0.03))
	}

	private func sectionHeader(_ title: String) -> some View {
		Text(title.uppercased())
			.font(.caption2.weight(.semibold))
			.foregroundStyle(.secondary)
			.tracking(0.5)
			.padding(.horizontal, 16)
			.padding(.top, 12)
			.padding(.bottom, 4)
	}

	private var footer: some View {
		HStack(spacing: 4) {
			if !model.hiddenEvents.isEmpty {
				SubtleButton(
					title: "\(model.hiddenEvents.count) hidden",
					systemImage: "eye.slash"
				) {
					model.showHiddenEvents()
				}
			}

			SubtleButton(
				title: model.copiedConfigPath ? "Copied" : "Copy Config Path",
				systemImage: model.copiedConfigPath ? "checkmark" : "doc.on.doc",
				tint: model.copiedConfigPath ? Color.accentColor : nil
			) {
				model.triggerCopyConfigPath()
			}

			Spacer()

			SubtleButton(title: "Quit", systemImage: "power") {
				model.onQuit?()
			}
		}
		.padding(.horizontal, 8)
		.padding(.vertical, 6)
	}
}

private struct EventRow: View {
	let event: CalendarEvent
	let onOpenURL: (String) -> Void
	let onHide: (String) -> Void
	let onShowDetails: () -> Void

	@State private var isHovered = false

	private var isOngoing: Bool {
		event.ongoing == true || event.timePrimary == "Now"
	}

	private var isStale: Bool {
		event.stale == true
	}

	private var accentBarColor: Color {
		if isStale { return .red }
		if isOngoing { return .accentColor }
		return .secondary.opacity(0.35)
	}

	private var rowBackground: Color {
		if isStale {
			return Color.red.opacity(isHovered ? 0.13 : 0.06)
		}
		if isOngoing {
			return Color.accentColor.opacity(isHovered ? 0.16 : 0.09)
		}
		return Color.primary.opacity(isHovered ? 0.075 : 0)
	}

	var body: some View {
		HStack(alignment: .center, spacing: 10) {
			Button(action: onShowDetails) {
				rowContent
					.frame(maxWidth: .infinity, alignment: .leading)
			}
			.buttonStyle(.plain)

			if let meetingURL = event.meetingURL, !meetingURL.isEmpty {
				JoinPillButton(title: "Join", prominent: isOngoing) {
					onOpenURL(meetingURL)
				}
			} else if isHovered {
				Image(systemName: "chevron.right")
					.font(.caption2.weight(.semibold))
					.foregroundStyle(.tertiary)
			}
		}
		.padding(.horizontal, 10)
		.padding(.vertical, 8)
		.background(
			RoundedRectangle(cornerRadius: 10, style: .continuous)
				.fill(rowBackground)
		)
		.padding(.horizontal, 6)
		.contentShape(Rectangle())
		.onHover { hovering in
			withAnimation(.easeOut(duration: 0.12)) {
				isHovered = hovering
			}
		}
		.onRightClick { onHide(event.uid) }
		.accessibilityElement(children: .combine)
		.accessibilityLabel(accessibilityLabel)
	}

	private var rowContent: some View {
		HStack(alignment: .top, spacing: 10) {
			TimeColumn(event: event, isOngoing: isOngoing)
				.frame(width: 60, alignment: .trailing)

			RoundedRectangle(cornerRadius: 1.25, style: .continuous)
				.fill(accentBarColor)
				.frame(width: 2.5)
				.padding(.vertical, 2)

			VStack(alignment: .leading, spacing: 2) {
				HStack(alignment: .firstTextBaseline, spacing: 5) {
					if isOngoing {
						Circle()
							.fill(Color.accentColor)
							.frame(width: 6, height: 6)
							.offset(y: -1)
					}
					Text(event.summary)
						.font(.body.weight(.medium))
						.foregroundStyle(isStale ? Color.red : Color.primary)
						.lineLimit(2)
					if isStale {
						Image(systemName: "exclamationmark.triangle.fill")
							.font(.caption)
							.foregroundStyle(Color.red)
							.help("Stale event")
					}
				}

				if let location = event.cleanLocation, !location.isEmpty {
					Label(location, systemImage: "mappin.and.ellipse")
						.font(.caption)
						.foregroundStyle(.secondary)
						.lineLimit(1)
				}

				if let source = event.source, !source.isEmpty {
					Text(source)
						.font(.caption2)
						.foregroundStyle(.tertiary)
						.lineLimit(1)
				}
			}

			Spacer(minLength: 4)
		}
	}

	private var accessibilityLabel: Text {
		var parts = [event.summary, event.timeText]
		if let location = event.cleanLocation, !location.isEmpty {
			parts.append(location)
		}
		return Text(parts.joined(separator: ", "))
	}
}

private struct AllDayToggleBar: View {
	let count: Int
	let preview: String
	let expanded: Bool
	let onToggle: () -> Void

	@State private var isHovered = false

	var body: some View {
		Button(action: onToggle) {
			HStack(spacing: 6) {
				Image(systemName: "sun.max")
					.font(.caption2.weight(.semibold))
					.foregroundStyle(.secondary)
				Text("ALL DAY")
					.font(.caption2.weight(.semibold))
					.foregroundStyle(.secondary)
					.tracking(0.5)
				Text("\(count)")
					.font(.caption2.monospacedDigit().weight(.semibold))
					.foregroundStyle(.secondary)
					.padding(.horizontal, 5)
					.padding(.vertical, 1)
					.background(Capsule().fill(Color.primary.opacity(0.08)))
				if !expanded && !preview.isEmpty {
					Text(preview)
						.font(.caption)
						.foregroundStyle(.secondary)
						.lineLimit(1)
						.truncationMode(.tail)
				}
				Spacer(minLength: 6)
				Image(systemName: expanded ? "chevron.down" : "chevron.right")
					.font(.system(size: 10, weight: .semibold))
					.foregroundStyle(.tertiary)
			}
			.padding(.horizontal, 14)
			.padding(.vertical, 7)
			.background(Color.primary.opacity(isHovered ? 0.05 : 0))
			.contentShape(Rectangle())
		}
		.buttonStyle(.plain)
		.onHover { hovering in
			withAnimation(.easeOut(duration: 0.12)) {
				isHovered = hovering
			}
		}
		.accessibilityLabel(Text(expanded ? "Collapse \(count) all-day events" : "Expand \(count) all-day events"))
	}
}

private struct AllDayRow: View {
	let event: CalendarEvent
	let onOpenURL: (String) -> Void
	let onHide: () -> Void
	let onShowDetails: () -> Void

	@State private var isHovered = false

	var body: some View {
		HStack(alignment: .center, spacing: 8) {
			Button(action: onShowDetails) {
				HStack(alignment: .firstTextBaseline, spacing: 8) {
					Text(event.summary)
						.font(.caption.weight(.medium))
						.foregroundStyle(event.stale == true ? Color.red : Color.primary)
						.lineLimit(1)
						.truncationMode(.tail)
					Spacer(minLength: 4)
					if let metadata = allDayMetadata, !metadata.isEmpty {
						Text(metadata)
							.font(.caption2)
							.foregroundStyle(.tertiary)
							.lineLimit(1)
							.truncationMode(.middle)
					}
				}
				.frame(maxWidth: .infinity, alignment: .leading)
			}
			.buttonStyle(.plain)

			if let meetingURL = event.meetingURL, !meetingURL.isEmpty {
				JoinPillButton(title: "Join", prominent: false) {
					onOpenURL(meetingURL)
				}
			} else if isHovered {
				Image(systemName: "chevron.right")
					.font(.system(size: 9, weight: .semibold))
					.foregroundStyle(.tertiary)
			}
		}
		.padding(.horizontal, 10)
		.padding(.vertical, 5)
		.background(
			RoundedRectangle(cornerRadius: 8, style: .continuous)
				.fill(Color.primary.opacity(isHovered ? 0.075 : 0))
		)
		.padding(.horizontal, 6)
		.contentShape(Rectangle())
		.onHover { hovering in
			withAnimation(.easeOut(duration: 0.12)) {
				isHovered = hovering
			}
		}
		.onRightClick(perform: onHide)
		.accessibilityElement(children: .combine)
		.accessibilityLabel(Text([event.summary, event.timeText].joined(separator: ", ")))
	}

	private var allDayMetadata: String? {
		let value = event.metadata ?? event.source ?? ""
		return value.isEmpty ? nil : value
	}
}

private struct NavigationHeader: View {
	let title: String
	let onBack: () -> Void

	var body: some View {
		HStack(spacing: 6) {
			SubtleIconButton(systemImage: "chevron.left", helpText: "Back (Esc)", action: onBack)
			Text(title)
				.font(.headline)
			Spacer()
		}
		.padding(.horizontal, 10)
		.padding(.vertical, 10)
	}
}

private struct HiddenEventsView: View {
	let events: [CalendarEvent]
	let onBack: () -> Void
	let onUnhide: (String) -> Void

	var body: some View {
		VStack(spacing: 0) {
			NavigationHeader(title: "Hidden Events", onBack: onBack)
			Hairline()
			if events.isEmpty {
				ContentUnavailableView("No Hidden Events", systemImage: "eye.slash")
					.frame(maxWidth: .infinity, maxHeight: .infinity)
			} else {
				ScrollView {
					LazyVStack(alignment: .leading, spacing: 0) {
						Text("Select an event to restore it to your calendar list.")
							.font(.caption)
							.foregroundStyle(.secondary)
							.padding(.horizontal, 16)
							.padding(.vertical, 10)

						ForEach(Array(events.enumerated()), id: \.element.id) { index, event in
							HiddenEventRow(event: event) {
								onUnhide(event.uid)
							}
							if index < events.count - 1 {
								Hairline().padding(.horizontal, 16)
							}
						}
					}
					.padding(.bottom, 8)
				}
				.scrollEdgeEffectStyle(.soft, for: [.top, .bottom])
			}
		}
	}
}

private struct HiddenEventRow: View {
	let event: CalendarEvent
	let onUnhide: () -> Void

	@State private var isHovered = false

	var body: some View {
		HStack(alignment: .center, spacing: 10) {
			VStack(alignment: .leading, spacing: 2) {
				Text(event.summary)
					.font(.body.weight(.medium))
					.foregroundStyle(event.stale == true ? Color.red : Color.primary)
					.lineLimit(2)
				Text(event.timeText)
					.font(.caption)
					.foregroundStyle(.secondary)
					.lineLimit(1)
			}
			Spacer(minLength: 8)
			SubtleButton(title: "Unhide", systemImage: "eye", action: onUnhide)
		}
		.padding(.horizontal, 10)
		.padding(.vertical, 8)
		.background(
			RoundedRectangle(cornerRadius: 10, style: .continuous)
				.fill(Color.primary.opacity(isHovered ? 0.075 : 0))
		)
		.padding(.horizontal, 6)
		.onHover { hovering in
			withAnimation(.easeOut(duration: 0.12)) {
				isHovered = hovering
			}
		}
	}
}

private struct SyncErrorsView: View {
	let errors: [String]
	let loading: Bool
	let onBack: () -> Void
	let onRetrySync: () -> Void

	var body: some View {
		VStack(spacing: 0) {
			NavigationHeader(title: "Sync Errors", onBack: onBack)
			Hairline()
			ScrollView {
				LazyVStack(alignment: .leading, spacing: 10) {
					ForEach(Array(errors.enumerated()), id: \.offset) { _, message in
						HStack(alignment: .top, spacing: 10) {
							Image(systemName: "exclamationmark.triangle.fill")
								.foregroundStyle(.red)
								.padding(.top, 2)
							Text(message)
								.font(.callout)
								.textSelection(.enabled)
								.fixedSize(horizontal: false, vertical: true)
						}
						.frame(maxWidth: .infinity, alignment: .leading)
						.padding(12)
						.background(
							RoundedRectangle(cornerRadius: 10, style: .continuous)
								.fill(Color.red.opacity(0.08))
						)
					}
				}
				.padding(14)
			}
			.scrollEdgeEffectStyle(.soft, for: [.top, .bottom])
			Hairline()
			HStack {
				Spacer()
				SubtleButton(
					title: loading ? "Syncing…" : "Retry Sync",
					systemImage: "arrow.clockwise",
					tint: Color.accentColor,
					action: onRetrySync
				)
				.disabled(loading)
				Spacer()
			}
			.padding(.vertical, 6)
		}
	}
}

private struct DetailLine: View {
	let systemImage: String
	let label: String?
	let value: String
	let copyableValue: String?

	@State private var copied = false

	init(systemImage: String, label: String? = nil, value: String, copyableValue: String? = nil) {
		self.systemImage = systemImage
		self.label = label
		self.value = value
		self.copyableValue = copyableValue
	}

	var body: some View {
		HStack(alignment: .firstTextBaseline, spacing: 10) {
			Image(systemName: systemImage)
				.frame(width: 16)
				.foregroundStyle(Color.secondary)
			VStack(alignment: .leading, spacing: 1) {
				if let label {
					Text(label)
						.font(.caption2)
						.foregroundStyle(.secondary)
				}
				Text(value)
					.font(.callout)
					.foregroundStyle(.primary)
					.textSelection(.enabled)
					.fixedSize(horizontal: false, vertical: true)
			}
			Spacer(minLength: 6)
			if let copyableValue {
				Button {
					NSPasteboard.general.clearContents()
					NSPasteboard.general.setString(copyableValue, forType: .string)
					copied = true
					DispatchQueue.main.asyncAfter(deadline: .now() + 1.5) {
						copied = false
					}
				} label: {
					Image(systemName: copied ? "checkmark" : "doc.on.doc")
						.font(.caption)
						.foregroundStyle(copied ? Color.accentColor : Color.secondary)
				}
				.buttonStyle(.plain)
				.help("Copy \(label ?? "value")")
			}
		}
	}
}

private struct EventDetailView: View {
	let event: CalendarEvent
	let onBack: () -> Void
	let onOpenURL: (String) -> Void
	let onHide: (String) -> Void

	private var isOngoing: Bool {
		event.ongoing == true || event.timePrimary == "Now"
	}

	var body: some View {
		VStack(spacing: 0) {
			NavigationHeader(title: "Event Details", onBack: onBack)
			Hairline()
			ScrollView {
				VStack(alignment: .leading, spacing: 14) {
					VStack(alignment: .leading, spacing: 6) {
						if isOngoing || event.stale == true {
							HStack(spacing: 6) {
								if isOngoing {
									Label("In Progress", systemImage: "dot.radiowaves.left.and.right")
										.font(.caption2.weight(.semibold))
										.foregroundStyle(Color.accentColor)
								}
								if event.stale == true {
									Label("Stale", systemImage: "exclamationmark.triangle.fill")
										.font(.caption2.weight(.semibold))
										.foregroundStyle(.red)
								}
							}
						}

						Text(event.summary)
							.font(.title3.weight(.semibold))
							.foregroundStyle(event.stale == true ? Color.red : Color.primary)
							.textSelection(.enabled)
							.fixedSize(horizontal: false, vertical: true)

						Label(event.timeText, systemImage: "clock")
							.font(.callout)
							.foregroundStyle(.secondary)
					}

					Hairline()

					VStack(alignment: .leading, spacing: 10) {
						if let location = event.cleanLocation, !location.isEmpty {
							DetailLine(systemImage: "mappin.and.ellipse", value: location)
						}
						if let service = event.meetingService, !service.isEmpty, service != event.cleanLocation {
							DetailLine(systemImage: "video", value: service)
						}
						if let meetingID = event.meetingID, !meetingID.isEmpty {
							DetailLine(systemImage: "number", label: "Meeting ID", value: meetingID, copyableValue: meetingID)
						}
						if let passcode = event.meetingPasscode, !passcode.isEmpty {
							DetailLine(systemImage: "key", label: "Passcode", value: passcode, copyableValue: passcode)
						}
						if let dialIn = event.meetingDialIn, !dialIn.isEmpty {
							DetailLine(systemImage: "phone", label: "Dial-in", value: dialIn, copyableValue: dialIn)
						}
						if let phoneID = event.meetingPhoneID, !phoneID.isEmpty {
							DetailLine(systemImage: "phone.badge.plus", label: "Phone conference ID", value: phoneID, copyableValue: phoneID)
						}
						if let organizer = event.organizer, !organizer.isEmpty {
							DetailLine(systemImage: "person", label: "Organizer", value: organizer)
						}
						if let source = event.source, !source.isEmpty {
							DetailLine(systemImage: "folder", label: "Calendar", value: source)
						}
					}

					if let description = cleanDescription, !description.isEmpty {
						Hairline()
						VStack(alignment: .leading, spacing: 6) {
							Text("NOTES")
								.font(.caption2.weight(.semibold))
								.foregroundStyle(.secondary)
								.tracking(0.5)
							Text(description)
								.font(.callout)
								.textSelection(.enabled)
								.fixedSize(horizontal: false, vertical: true)
						}
					}
				}
				.padding(16)
			}
			.scrollEdgeEffectStyle(.soft, for: [.top, .bottom])
			Hairline()
			HStack(spacing: 8) {
				SubtleButton(title: "Hide", systemImage: "eye.slash", role: .destructive) {
					onHide(event.uid)
				}
				Spacer()
				if let meetingURL = event.meetingURL, !meetingURL.isEmpty {
					JoinPillButton(title: "Join Meeting", prominent: true) {
						onOpenURL(meetingURL)
					}
				}
			}
			.padding(.horizontal, 12)
			.padding(.vertical, 8)
		}
	}

	private var cleanDescription: String? {
		guard let description = event.description else { return nil }
		return description
			.replacingOccurrences(of: "<[^>]+>", with: "", options: .regularExpression)
			.replacingOccurrences(of: "&nbsp;", with: " ")
			.trimmingCharacters(in: .whitespacesAndNewlines)
	}
}

private struct TimeColumn: View {
	let event: CalendarEvent
	let isOngoing: Bool

	var body: some View {
		VStack(alignment: .trailing, spacing: 1) {
			Text(event.timePrimaryText)
				.font(.callout.monospacedDigit().weight(.medium))
				.foregroundStyle(
					event.stale == true
						? Color.red
						: (isOngoing ? Color.accentColor : Color.primary)
				)
				.lineLimit(1)
			if !event.timeSecondaryText.isEmpty {
				Text(event.timeSecondaryText)
					.font(.caption2.monospacedDigit())
					.foregroundStyle(.secondary)
					.lineLimit(1)
			}
		}
	}
}

private struct BorderlessSearchField: NSViewRepresentable {
	@Binding var text: String
	@Binding var focusRequest: Int

	func makeCoordinator() -> Coordinator {
		Coordinator(text: $text)
	}

	func makeNSView(context: Context) -> NSTextField {
		let field = NSTextField()
		field.placeholderString = "Search events…"
		field.delegate = context.coordinator
		field.isBordered = false
		field.isBezeled = false
		field.drawsBackground = false
		field.focusRingType = .none
		field.font = .systemFont(ofSize: NSFont.smallSystemFontSize + 1)
		field.textColor = .labelColor
		field.usesSingleLineMode = true
		field.cell?.isScrollable = true
		field.cell?.wraps = false
		return field
	}

	func updateNSView(_ field: NSTextField, context: Context) {
		if field.stringValue != text {
			field.stringValue = text
		}
		guard context.coordinator.focusRequest != focusRequest else { return }
		context.coordinator.focusRequest = focusRequest
		DispatchQueue.main.async {
			field.window?.makeKey()
			field.window?.makeFirstResponder(field)
		}
	}

	final class Coordinator: NSObject, NSTextFieldDelegate {
		@Binding var text: String
		var focusRequest = 0

		init(text: Binding<String>) {
			_text = text
		}

		func controlTextDidChange(_ obj: Notification) {
			guard let field = obj.object as? NSTextField else { return }
			text = field.stringValue
		}
	}
}

private struct RightClickHandler: NSViewRepresentable {
	let action: () -> Void

	func makeNSView(context: Context) -> RightClickNSView {
		let view = RightClickNSView()
		view.action = action
		return view
	}

	func updateNSView(_ view: RightClickNSView, context: Context) {
		view.action = action
	}
}

private final class RightClickNSView: NSView {
	var action: (() -> Void)?

	override func hitTest(_ point: NSPoint) -> NSView? {
		guard let currentEvent = window?.currentEvent else { return nil }
		switch currentEvent.type {
		case .rightMouseDown, .rightMouseUp:
			return self
		default:
			return nil
		}
	}

	override func rightMouseUp(with event: NSEvent) {
		action?()
	}
}

private extension View {
	func onRightClick(perform action: @escaping () -> Void) -> some View {
		overlay(RightClickHandler(action: action).frame(maxWidth: .infinity, maxHeight: .infinity))
	}
}

private extension CalendarEvent {
	var sectionTitle: String {
		if let section, !section.isEmpty {
			return section
		}
		return "Later"
	}

	var timePrimaryText: String {
		if allDay == true {
			return "All day"
		}
		if let timePrimary, !timePrimary.isEmpty {
			return timePrimary
		}
		return timeText
	}

	var timeSecondaryText: String {
		if allDay == true {
			return ""
		}
		return timeSecondary ?? ""
	}

	var cleanLocation: String? {
		guard let location else { return nil }
		let cleaned = location
			.replacingOccurrences(of: "\\r\\n", with: ", ")
			.replacingOccurrences(of: "\\n", with: ", ")
			.replacingOccurrences(of: "\\,", with: ",")
			.replacingOccurrences(of: "\r\n", with: ", ")
			.replacingOccurrences(of: "\n", with: ", ")
			.trimmingCharacters(in: .whitespacesAndNewlines)
		return cleaned.isEmpty ? nil : cleaned
	}
}

private actor EventKitFetcher {
	private let store = EKEventStore()

	func fetchEvents(startISO: String, endISO: String, calendarFilter: [String]?) async throws -> [RawCalendarEvent] {
		guard let startDate = parseISO8601(startISO), let endDate = parseISO8601(endISO) else {
			throw NSError(domain: "CalBar", code: 1, userInfo: [NSLocalizedDescriptionKey: "invalid calendar date range"])
		}

		try await ensureAuthorized()
		store.refreshSourcesIfNecessary()

		let allCalendars = store.calendars(for: .event)
		let selectedCalendars: [EKCalendar]
		let filterNames = (calendarFilter ?? [])
			.map { $0.trimmingCharacters(in: .whitespacesAndNewlines).lowercased() }
			.filter { !$0.isEmpty }

		if filterNames.isEmpty {
			selectedCalendars = allCalendars
		} else {
			selectedCalendars = allCalendars.filter { cal in
				let title = cal.title.lowercased()
				let qualified = "\(cal.source.title)/\(cal.title)".lowercased()
				return filterNames.contains(title) || filterNames.contains(qualified)
			}
			if selectedCalendars.isEmpty {
				return []
			}
		}

		let predicate = store.predicateForEvents(withStart: startDate, end: endDate, calendars: selectedCalendars)
		let ekEvents = store.events(matching: predicate)

		let formatter = ISO8601DateFormatter()
		formatter.formatOptions = [.withInternetDateTime]

		var results: [RawCalendarEvent] = []
		results.reserveCapacity(ekEvents.count)

		for ekEvent in ekEvents {
			if ekEvent.status == .canceled {
				continue
			}
			guard let evStart = ekEvent.startDate, let evEndRaw = ekEvent.endDate else {
				continue
			}

			var evEnd = evEndRaw
			if ekEvent.isAllDay {
				// EventKit uses inclusive 23:59:59 end dates for all-day events;
				// normalize to exclusive next-day midnight to match ICS/Graph conventions.
				let cal = Calendar.current
				let comps = cal.dateComponents([.hour, .minute, .second], from: evEnd)
				if (comps.hour ?? 0) != 0 || (comps.minute ?? 0) != 0 || (comps.second ?? 0) != 0 {
					let endDayStart = cal.startOfDay(for: evEnd)
					if let nextDay = cal.date(byAdding: .day, value: 1, to: endDayStart) {
						evEnd = nextDay
					}
				}
			}

			let baseID = ekEvent.calendarItemExternalIdentifier
				?? ekEvent.eventIdentifier
				?? ekEvent.calendarItemIdentifier
			let uid = "\(baseID)_\(Int(evStart.timeIntervalSince1970))"

			var organizer: String?
			if let org = ekEvent.organizer {
				let rawURL = org.url.absoluteString
				if rawURL.lowercased().hasPrefix("mailto:") {
					organizer = String(rawURL.dropFirst(7))
				} else if let name = org.name, !name.isEmpty {
					organizer = name
				} else if !rawURL.isEmpty {
					organizer = rawURL
				}
			}

			var notifyAt: [String] = []
			if let alarms = ekEvent.alarms {
				for alarm in alarms {
					if let abs = alarm.absoluteDate {
						notifyAt.append(formatter.string(from: abs))
					} else {
						let trigger = evStart.addingTimeInterval(alarm.relativeOffset)
						notifyAt.append(formatter.string(from: trigger))
					}
				}
			}

			results.append(RawCalendarEvent(
				uid: uid,
				summary: ekEvent.title ?? "",
				description: ekEvent.notes,
				location: ekEvent.location,
				start: formatter.string(from: evStart),
				end: formatter.string(from: evEnd),
				allDay: ekEvent.isAllDay,
				organizer: organizer,
				calendarName: ekEvent.calendar?.title,
				url: ekEvent.url?.absoluteString,
				notifyAt: notifyAt.isEmpty ? nil : notifyAt
			))
		}

		return results
	}

	private func ensureAuthorized() async throws {
		switch EKEventStore.authorizationStatus(for: .event) {
		case .fullAccess:
			return
		case .notDetermined:
			let granted = try await store.requestFullAccessToEvents()
			if !granted {
				throw NSError(domain: "CalBar", code: 2, userInfo: [
					NSLocalizedDescriptionKey: "macOS Calendar access denied; enable CalBar in System Settings > Privacy & Security > Calendars",
				])
			}
		default:
			throw NSError(domain: "CalBar", code: 2, userInfo: [
				NSLocalizedDescriptionKey: "macOS Calendar access denied; enable CalBar in System Settings > Privacy & Security > Calendars",
			])
		}
	}

	private func parseISO8601(_ value: String) -> Date? {
		let withFrac = ISO8601DateFormatter()
		withFrac.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
		if let date = withFrac.date(from: value) {
			return date
		}
		let plain = ISO8601DateFormatter()
		plain.formatOptions = [.withInternetDateTime]
		return plain.date(from: value)
	}
}

private final class GlassPopoverPanel: NSPanel {
	override var canBecomeKey: Bool { true }
	override var canBecomeMain: Bool { false }
}

@MainActor
final class HelperApp: NSObject, NSApplicationDelegate, NSWindowDelegate, UNUserNotificationCenterDelegate {
	private static let meetingCategoryID = "calbar.meeting"
	private let panelSize = NSSize(width: 400, height: 560)
	private let statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.squareLength)
	private let model = CalendarModel()
	private let encoder = JSONEncoder()
	private let eventKit = EventKitFetcher()
	private var keyMonitor: Any?
	private var globalClickMonitor: Any?
	private var lastClosedAt: Date = .distantPast
	private var notificationCenter: UNUserNotificationCenter?
	private var notificationsAuthorized = false

	// IPC handles: stdin/stdout in --helper mode, or pipes to sibling Go daemon in .app mode.
	private var inputHandle: FileHandle = FileHandle.standardInput
	private var outputHandle: FileHandle = FileHandle.standardOutput
	private var backendProcess: Process?
	private var backendStdinPipe: Pipe?
	private var backendStdoutPipe: Pipe?
	private var sigTermSource: DispatchSourceSignal?
	private var sigIntSource: DispatchSourceSignal?

	private lazy var hostingController: NSHostingController<CalendarPopoverView> = {
		let controller = NSHostingController(rootView: CalendarPopoverView(model: model))
		controller.view.wantsLayer = true
		controller.view.layer?.backgroundColor = NSColor.clear.cgColor
		return controller
	}()

	private lazy var panel: GlassPopoverPanel = {
		let panel = GlassPopoverPanel(
			contentRect: NSRect(origin: .zero, size: panelSize),
			styleMask: [.borderless, .nonactivatingPanel],
			backing: .buffered,
			defer: false
		)
		panel.isOpaque = false
		panel.backgroundColor = .clear
		panel.hasShadow = true
		panel.level = .popUpMenu
		panel.isMovable = false
		panel.hidesOnDeactivate = false
		panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .transient]
		panel.delegate = self

		let glassView = NSGlassEffectView(frame: NSRect(origin: .zero, size: panelSize))
		glassView.style = .regular
		glassView.cornerRadius = 22
		glassView.autoresizingMask = [.width, .height]

		let contentView = hostingController.view
		contentView.frame = glassView.bounds
		contentView.autoresizingMask = [.width, .height]
		glassView.contentView = contentView

		panel.contentView = glassView
		return panel
	}()

	func applicationDidFinishLaunching(_ notification: Notification) {
		NSApp.setActivationPolicy(.accessory)

		model.onOpenURL = { [weak self] url in self?.send(HelperEvent(type: "open_url", url: url)) }
		model.onSync = { [weak self] in self?.send(HelperEvent(type: "sync")) }
		model.onHide = { [weak self] uid in self?.send(HelperEvent(type: "hide_event", uid: uid)) }
		model.onUnhide = { [weak self] uid in self?.send(HelperEvent(type: "unhide_event", uid: uid)) }
		model.onCopyConfigPath = { [weak self] in self?.send(HelperEvent(type: "copy_config_path")) }
		model.onQuit = { [weak self] in self?.send(HelperEvent(type: "quit")) }

		keyMonitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { [weak self] event in
			guard let self, self.panel.isVisible else { return event }
			if event.modifierFlags.contains(.command), event.charactersIgnoringModifiers?.lowercased() == "f" {
				self.model.popToList()
				self.model.requestSearchFocus()
				return nil
			}
			if event.keyCode == 53 {
				if self.model.route != .list {
					self.model.popToList()
				} else if !self.model.searchText.isEmpty {
					self.model.searchText = ""
				} else {
					self.hidePanel()
				}
				return nil
			}
			return event
		}

		globalClickMonitor = NSEvent.addGlobalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) { [weak self] _ in
			DispatchQueue.main.async {
				guard let self, self.panel.isVisible else { return }
				let mouseLocation = NSEvent.mouseLocation
				if self.panel.frame.contains(mouseLocation) {
					return
				}
				if let statusFrame = self.statusItem.button?.window?.frame, statusFrame.contains(mouseLocation) {
					return
				}
				self.hidePanel()
			}
		}

		if let button = statusItem.button {
			button.target = self
			button.action = #selector(statusItemClicked)
			button.sendAction(on: [.leftMouseUp, .rightMouseUp])
			button.toolTip = "CalBar"
			button.imagePosition = .imageOnly
			button.setAccessibilityLabel("CalBar")
		}
		setTrayState("normal")
		setupNotifications()
		if !CommandLine.arguments.contains("--helper"), Bundle.main.bundleIdentifier != nil {
			redirectDevNullStderrToLog()
			installSignalHandlers()
			guard startManagedBackend() else {
				NSApp.terminate(nil)
				return
			}
		}
		readCommands()
	}

	func applicationShouldHandleReopen(_ sender: NSApplication, hasVisibleWindows flag: Bool) -> Bool {
		showPanel()
		return true
	}

	private func redirectDevNullStderrToLog() {
		var stderrStat = stat()
		var devNullStat = stat()
		guard fstat(STDERR_FILENO, &stderrStat) == 0,
			  stat("/dev/null", &devNullStat) == 0,
			  stderrStat.st_dev == devNullStat.st_dev,
			  stderrStat.st_ino == devNullStat.st_ino else {
			return
		}
		let logDir = FileManager.default.homeDirectoryForCurrentUser.appendingPathComponent("Library/Logs")
		try? FileManager.default.createDirectory(at: logDir, withIntermediateDirectories: true)
		let logPath = logDir.appendingPathComponent("calbar.log").path
		let fd = open(logPath, O_CREAT | O_WRONLY | O_APPEND, 0o644)
		if fd >= 0 {
			dup2(fd, STDERR_FILENO)
			close(fd)
		}
	}

	private func installSignalHandlers() {
		signal(SIGTERM, SIG_IGN)
		let term = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .main)
		term.setEventHandler { [weak self] in
			self?.send(HelperEvent(type: "quit"))
			DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) {
				NSApp.terminate(nil)
			}
		}
		term.resume()
		sigTermSource = term

		signal(SIGINT, SIG_IGN)
		let intr = DispatchSource.makeSignalSource(signal: SIGINT, queue: .main)
		intr.setEventHandler { [weak self] in
			self?.send(HelperEvent(type: "quit"))
			DispatchQueue.main.asyncAfter(deadline: .now() + 0.5) {
				NSApp.terminate(nil)
			}
		}
		intr.resume()
		sigIntSource = intr
	}

	private func startManagedBackend() -> Bool {
		guard let exeURL = Bundle.main.executableURL else {
			fputs("calbar: could not determine executable URL\n", stderr)
			return false
		}
		let backendURL = exeURL.deletingLastPathComponent().appendingPathComponent("calbar-daemon")
		guard FileManager.default.isExecutableFile(atPath: backendURL.path) else {
			fputs("calbar: backend executable not found at \(backendURL.path)\n", stderr)
			return false
		}

		let stdinPipe = Pipe()
		let stdoutPipe = Pipe()

		let proc = Process()
		proc.executableURL = backendURL
		proc.arguments = CommandLine.arguments.dropFirst().filter { !$0.hasPrefix("-psn_") }
		var env = ProcessInfo.processInfo.environment
		env["CALBAR_STDIO_FRONTEND"] = "1"
		proc.environment = env
		proc.standardInput = stdinPipe
		proc.standardOutput = stdoutPipe
		proc.standardError = FileHandle.standardError
		proc.terminationHandler = { _ in
			DispatchQueue.main.async {
				NSApp.terminate(nil)
			}
		}

		do {
			try proc.run()
		} catch {
			fputs("calbar: failed to start backend: \(error)\n", stderr)
			return false
		}

		self.backendProcess = proc
		self.backendStdinPipe = stdinPipe
		self.backendStdoutPipe = stdoutPipe
		self.inputHandle = stdoutPipe.fileHandleForReading
		self.outputHandle = stdinPipe.fileHandleForWriting
		return true
	}

	private func setupNotifications() {
		guard Bundle.main.bundleIdentifier != nil else {
			return
		}
		let center = UNUserNotificationCenter.current()
		center.delegate = self
		let joinAction = UNNotificationAction(
			identifier: "join",
			title: "Join Meeting",
			options: [.foreground]
		)
		let meetingCategory = UNNotificationCategory(
			identifier: Self.meetingCategoryID,
			actions: [joinAction],
			intentIdentifiers: [],
			options: []
		)
		center.setNotificationCategories([meetingCategory])
		self.notificationCenter = center
		center.requestAuthorization(options: [.alert, .sound]) { [weak self] granted, error in
			DispatchQueue.main.async {
				if let error {
					fputs("calbar-macos-helper: notification authorization error (falling back to osascript): \(error)\n", stderr)
					self?.notificationsAuthorized = false
					return
				}
				self?.notificationsAuthorized = granted
				if !granted {
					fputs("calbar-macos-helper: notification permission not granted (falling back to osascript)\n", stderr)
				}
			}
		}
	}

	private func sendNotification(_ payload: NotificationPayload) {
		if let center = notificationCenter {
			center.getNotificationSettings { [weak self] settings in
				let status = settings.authorizationStatus
				DispatchQueue.main.async {
					guard let self, let center = self.notificationCenter else { return }
					switch status {
					case .authorized, .provisional:
						self.notificationsAuthorized = true
						self.deliverUserNotification(center: center, payload: payload)
					case .notDetermined:
						center.requestAuthorization(options: [.alert, .sound]) { [weak self] granted, error in
							DispatchQueue.main.async {
								guard let self, let center = self.notificationCenter else { return }
								if error == nil && granted {
									self.notificationsAuthorized = true
									self.deliverUserNotification(center: center, payload: payload)
								} else {
									self.notificationsAuthorized = false
									self.deliverFallbackNotification(payload)
								}
							}
						}
					default:
						self.notificationsAuthorized = false
						self.deliverFallbackNotification(payload)
					}
				}
			}
			return
		}

		deliverFallbackNotification(payload)
	}

	private func deliverUserNotification(center: UNUserNotificationCenter, payload: NotificationPayload) {
		let content = UNMutableNotificationContent()
		content.title = payload.summary
		if let body = payload.body, !body.isEmpty {
			content.body = body
		}
		content.sound = .default
		if payload.urgency == "critical" {
			content.interruptionLevel = .timeSensitive
		}
		let hasJoin = payload.actions?.contains(where: { $0.key == "join" }) == true
		if hasJoin {
			content.categoryIdentifier = Self.meetingCategoryID
		}
		content.userInfo = [
			"notificationID": Int(payload.id),
			"hasJoin": hasJoin,
		]

		let request = UNNotificationRequest(
			identifier: "calbar-\(payload.id)",
			content: content,
			trigger: nil
		)
		center.add(request) { [weak self] error in
			if let error {
				fputs("calbar-macos-helper: deliver notification failed (falling back to osascript): \(error)\n", stderr)
				DispatchQueue.main.async {
					self?.deliverFallbackNotification(payload)
				}
			}
		}
	}

	private func deliverFallbackNotification(_ payload: NotificationPayload) {
		let summary = payload.summary
		let body = payload.body ?? ""
		DispatchQueue.global(qos: .utility).async {
			let proc = Process()
			proc.executableURL = URL(fileURLWithPath: "/usr/bin/osascript")
			proc.arguments = [
				"-e", "on run argv",
				"-e", "display notification (item 2 of argv) with title (item 1 of argv) sound name \"default\"",
				"-e", "end run",
				summary,
				body,
			]
			do {
				try proc.run()
				proc.waitUntilExit()
			} catch {
				fputs("calbar-macos-helper: osascript notification failed: \(error)\n", stderr)
			}
		}
	}

	nonisolated func userNotificationCenter(
		_ center: UNUserNotificationCenter,
		willPresent notification: UNNotification
	) async -> UNNotificationPresentationOptions {
		[.banner, .list, .sound]
	}

	nonisolated func userNotificationCenter(
		_ center: UNUserNotificationCenter,
		didReceive response: UNNotificationResponse
	) async {
		let actionID = response.actionIdentifier
		let userInfo = response.notification.request.content.userInfo
		let notifID = (userInfo["notificationID"] as? Int).flatMap { UInt32(exactly: $0) }
		let hasJoin = (userInfo["hasJoin"] as? Bool) ?? false

		await MainActor.run {
			if actionID == "join" || (actionID == UNNotificationDefaultActionIdentifier && hasJoin) {
				if let notifID {
					self.send(HelperEvent(type: "notification_action", notificationID: notifID, actionKey: "join"))
				}
			} else if actionID == UNNotificationDefaultActionIdentifier {
				self.showPanel()
			}
		}
	}

	func applicationWillTerminate(_ notification: Notification) {
		if let keyMonitor {
			NSEvent.removeMonitor(keyMonitor)
		}
		if let globalClickMonitor {
			NSEvent.removeMonitor(globalClickMonitor)
		}
		sigTermSource?.cancel()
		sigIntSource?.cancel()
		if let pipe = backendStdinPipe {
			try? pipe.fileHandleForWriting.close()
		}
		if let proc = backendProcess, proc.isRunning {
			proc.terminate()
		}
	}

	func windowDidResignKey(_ notification: Notification) {
		guard panel.isVisible else { return }
		let mouseLocation = NSEvent.mouseLocation
		if let statusFrame = statusItem.button?.window?.frame, statusFrame.contains(mouseLocation) {
			return
		}
		hidePanel()
	}

	@objc private func statusItemClicked() {
		if NSApp.currentEvent?.type == .rightMouseUp {
			showContextMenu()
			return
		}
		// Prevent instant re-open if resignKey just dismissed the panel on the same click.
		if !panel.isVisible && Date().timeIntervalSince(lastClosedAt) < 0.2 {
			return
		}
		send(HelperEvent(type: "activate"))
	}

	private func showContextMenu() {
		hidePanel()
		let menu = NSMenu()
		menu.addItem(menuItem(title: "Show Calendar", action: #selector(showCalendarFromMenu)))
		menu.addItem(menuItem(title: "Sync", action: #selector(syncFromMenu)))
		menu.addItem(menuItem(title: "Copy Config Path", action: #selector(copyConfigPathFromMenu)))
		menu.addItem(.separator())
		menu.addItem(menuItem(title: "Quit", action: #selector(quitFromMenu)))

		statusItem.menu = menu
		statusItem.button?.performClick(nil)
		statusItem.menu = nil
	}

	private func menuItem(title: String, action: Selector) -> NSMenuItem {
		let item = NSMenuItem(title: title, action: action, keyEquivalent: "")
		item.target = self
		return item
	}

	@objc private func showCalendarFromMenu() { showPanel() }
	@objc private func syncFromMenu() { send(HelperEvent(type: "sync")) }
	@objc private func copyConfigPathFromMenu() { send(HelperEvent(type: "copy_config_path")) }
	@objc private func quitFromMenu() { send(HelperEvent(type: "quit")) }

	private func readCommands() {
		let handle = inputHandle
		DispatchQueue.global(qos: .userInitiated).async { [weak self] in
			let decoder = JSONDecoder()
			var buffer = Data()
			let newline = UInt8(ascii: "\n")

			while true {
				let chunk = handle.availableData
				if chunk.isEmpty {
					break
				}
				buffer.append(chunk)
				while let range = buffer.firstRange(of: Data([newline])) {
					let lineData = Data(buffer[..<range.lowerBound])
					buffer.removeSubrange(..<range.upperBound)
					if lineData.isEmpty {
						continue
					}
					do {
						let command = try decoder.decode(Command.self, from: lineData)
						DispatchQueue.main.async { [weak self] in
							self?.handle(command)
						}
					} catch {
						fputs("calbar-macos-helper: invalid command: \(error)\n", stderr)
					}
				}
			}
			DispatchQueue.main.async { NSApp.terminate(nil) }
		}
	}

	private func handle(_ command: Command) {
		switch command.type {
		case "show":
			showPanel()
		case "hide":
			hidePanel()
		case "toggle":
			if panel.isVisible {
				hidePanel()
			} else {
				showPanel()
			}
		case "search":
			showPanel()
			model.resetNavigation()
			model.requestSearchFocus()
		case "set_tray_state":
			setTrayState(command.state ?? "normal")
		case "set_tooltip":
			statusItem.button?.toolTip = command.tooltip ?? "CalBar"
		case "set_events":
			model.updateEvents(command.events ?? [])
		case "set_hidden_events":
			model.updateHiddenEvents(command.hiddenEvents ?? [])
		case "set_loading":
			model.updateLoading(command.loading ?? false)
		case "set_stale":
			model.updateStale(command.stale ?? false)
		case "set_sync_errors":
			model.updateErrors(command.errors ?? [])
		case "send_notification":
			if let notif = command.notification {
				sendNotification(notif)
			}
		case "fetch_calendar_events":
			guard let requestID = command.requestID, let start = command.start, let end = command.end else {
				return
			}
			let calendars = command.calendars
			let fetcher = eventKit
			Task { [weak self] in
				do {
					let events = try await fetcher.fetchEvents(startISO: start, endISO: end, calendarFilter: calendars)
					await MainActor.run {
						self?.send(HelperEvent(type: "calendar_events", requestID: requestID, events: events))
					}
				} catch {
					await MainActor.run {
						self?.send(HelperEvent(type: "calendar_events", requestID: requestID, error: error.localizedDescription))
					}
				}
			}
		default:
			fputs("calbar-macos-helper: unknown command \(command.type)\n", stderr)
		}
	}

	private func positionPanel() {
		guard let buttonWindow = statusItem.button?.window else { return }
		let buttonFrame = buttonWindow.frame
		let screen = buttonWindow.screen ?? NSScreen.main
		let visibleFrame = screen?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)

		let margin: CGFloat = 8
		var x = buttonFrame.midX - panelSize.width / 2
		x = min(x, visibleFrame.maxX - panelSize.width - margin)
		x = max(x, visibleFrame.minX + margin)

		var y = buttonFrame.minY - panelSize.height - 6
		y = max(y, visibleFrame.minY + margin)

		panel.setFrame(NSRect(x: round(x), y: round(y), width: panelSize.width, height: panelSize.height), display: true)
	}

	private func showPanel() {
		model.resetNavigation()
		positionPanel()
		if !panel.isVisible {
			panel.alphaValue = 0
			panel.makeKeyAndOrderFront(nil)
			NSApp.activate()
			NSAnimationContext.runAnimationGroup { context in
				context.duration = 0.14
				context.timingFunction = CAMediaTimingFunction(name: .easeOut)
				panel.animator().alphaValue = 1
			}
		} else {
			panel.makeKeyAndOrderFront(nil)
			NSApp.activate()
		}
	}

	private func hidePanel() {
		guard panel.isVisible else { return }
		lastClosedAt = Date()
		model.resetNavigation()
		panel.orderOut(nil)
	}

	private func setTrayState(_ state: String) {
		let symbol: String
		switch state {
		case "imminent":
			symbol = "clock.badge.exclamationmark"
		case "stale":
			symbol = "exclamationmark.triangle"
		default:
			symbol = "calendar"
		}

		let image = NSImage(systemSymbolName: symbol, accessibilityDescription: "CalBar")
			?? NSImage(systemSymbolName: "calendar", accessibilityDescription: "CalBar")
		image?.isTemplate = true
		statusItem.button?.image = image
		statusItem.button?.contentTintColor = nil
	}

	private func send(_ event: HelperEvent) {
		do {
			var data = try encoder.encode(event)
			data.append(UInt8(ascii: "\n"))
			try outputHandle.write(contentsOf: data)
		} catch {
			fputs("calbar-macos-helper: encode event: \(error)\n", stderr)
		}
	}
}

MainActor.assumeIsolated {
	let app = NSApplication.shared
	let delegate = HelperApp()
	app.delegate = delegate
	app.run()
}
