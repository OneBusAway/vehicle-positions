import Foundation
import Testing
@testable import VehicleTracker

/// Arabic and Persian digits have a zero that is a dot, so a "·" beside a
/// number reads as one more digit (#944, #949). Those languages join facts
/// with the Arabic comma instead.
@Suite struct SeparatorTests {
    func bundle(_ language: String) throws -> Bundle {
        try #require(Bundle.main.path(forResource: language, ofType: "lproj").flatMap(Bundle.init(path:)))
    }

    /// Every string the app has in the language, each plural form included.
    func strings(_ language: String) throws -> [String] {
        var values: [String] = []
        func collect(_ node: Any) {
            if let string = node as? String { values.append(string) }
            if let dictionary = node as? [String: Any] { dictionary.values.forEach(collect) }
        }
        for type in ["strings", "stringsdict"] {
            let url = try #require(try bundle(language).url(forResource: "Localizable", withExtension: type), "\(language): Localizable.\(type)")
            let file = try #require(NSDictionary(contentsOf: url) as? [String: Any])
            #expect(!file.isEmpty, "\(language): Localizable.\(type) has strings")
            collect(file)
        }
        return values
    }

    @Test(arguments: ["ar", "fa"])
    func noStringUsesTheMiddleDot(language: String) throws {
        let values = try strings(language)
        #expect(values.contains { $0.contains("،") })
        let dotted = values.filter { $0.contains("·") }
        #expect(dotted.isEmpty, "\(language): \(dotted)")
    }

    /// Two facts, and the trip bar's time and reports sent.
    @Test(arguments: ["ar", "fa"])
    func factsAreJoinedWithTheArabicComma(language: String) throws {
        let bundle = try bundle(language)
        #expect(bundle.localizedString(forKey: "%@ · %@", value: nil, table: nil) == "%1$@، %2$@")
        #expect(bundle.localizedString(forKey: "·", value: nil, table: nil) == "،")
    }
}
