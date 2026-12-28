import AppKit
import Foundation
import WebKit

guard CommandLine.arguments.count == 3 else {
	fputs("usage: render-icon.swift <input.svg> <output.png>\n", stderr)
	exit(2)
}

let svgURL = URL(fileURLWithPath: CommandLine.arguments[1])
let outURL = URL(fileURLWithPath: CommandLine.arguments[2])
let svg = try String(contentsOf: svgURL, encoding: .utf8)

@MainActor
final class SVGRenderer: NSObject, WKNavigationDelegate {
	let webView: WKWebView
	let outURL: URL

	init(outURL: URL) {
		self.outURL = outURL
		let config = WKWebViewConfiguration()
		self.webView = WKWebView(frame: NSRect(x: 0, y: 0, width: 1024, height: 1024), configuration: config)
		super.init()
		webView.setValue(false, forKey: "drawsBackground")
		webView.navigationDelegate = self
	}

	func render(svg: String) {
		let html = "<!doctype html><html><body style='margin:0;padding:0;background:transparent;overflow:hidden;'>\(svg)</body></html>"
		webView.loadHTMLString(html, baseURL: nil)
	}

	func webView(_ webView: WKWebView, didFinish navigation: WKNavigation!) {
		let config = WKSnapshotConfiguration()
		config.rect = CGRect(x: 0, y: 0, width: 1024, height: 1024)
		config.snapshotWidth = 1024
		webView.takeSnapshot(with: config) { image, error in
			if let error {
				fputs("render-icon: snapshot failed: \(error)\n", stderr)
				exit(1)
			}
			guard let tiff = image?.tiffRepresentation,
				  let rep = NSBitmapImageRep(data: tiff),
				  let png = rep.representation(using: .png, properties: [:]) else {
				fputs("render-icon: PNG encoding failed\n", stderr)
				exit(1)
			}
			do {
				try png.write(to: self.outURL)
			} catch {
				fputs("render-icon: write failed: \(error)\n", stderr)
				exit(1)
			}
			NSApp.terminate(nil)
		}
	}
}

MainActor.assumeIsolated {
	let app = NSApplication.shared
	app.setActivationPolicy(.prohibited)
	let renderer = SVGRenderer(outURL: outURL)
	renderer.render(svg: svg)
	withExtendedLifetime(renderer) {
		app.run()
	}
}
