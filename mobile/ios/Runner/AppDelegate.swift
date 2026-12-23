import Flutter
import PushKit
import UIKit
import flutter_callkit_incoming

// PushKit VoIP pushes wake raceTalk for an incoming call. iOS requires the app to show the
// CallKit screen inside the push callback, so it is done here natively; the Dart side
// (lib/push.dart) then registers SIP and answers when the user taps Answer.
@main
@objc class AppDelegate: FlutterAppDelegate, FlutterImplicitEngineDelegate, PKPushRegistryDelegate {
  override func application(
    _ application: UIApplication,
    didFinishLaunchingWithOptions launchOptions: [UIApplication.LaunchOptionsKey: Any]?
  ) -> Bool {
    let voipRegistry = PKPushRegistry(queue: DispatchQueue.main)
    voipRegistry.delegate = self
    voipRegistry.desiredPushTypes = [PKPushType.voIP]
    return super.application(application, didFinishLaunchingWithOptions: launchOptions)
  }

  func didInitializeImplicitFlutterEngine(_ engineBridge: FlutterImplicitEngineBridge) {
    GeneratedPluginRegistrant.register(with: engineBridge.pluginRegistry)
  }

  func pushRegistry(_ registry: PKPushRegistry, didUpdate credentials: PKPushCredentials, for type: PKPushType) {
    let token = credentials.token.map { String(format: "%02x", $0) }.joined()
    SwiftFlutterCallkitIncomingPlugin.sharedInstance?.setDevicePushTokenVoIP(token)
  }

  func pushRegistry(_ registry: PKPushRegistry, didInvalidatePushTokenFor type: PKPushType) {
    SwiftFlutterCallkitIncomingPlugin.sharedInstance?.setDevicePushTokenVoIP("")
  }

  func pushRegistry(_ registry: PKPushRegistry, didReceiveIncomingPushWith payload: PKPushPayload,
                    for type: PKPushType, completion: @escaping () -> Void) {
    guard type == .voIP else { completion(); return }
    let p = payload.dictionaryPayload
    let caller = p["caller"] as? String ?? ""
    let name = p["caller_name"] as? String ?? ""
    let data = flutter_callkit_incoming.Data(id: UUID().uuidString,
                                             nameCaller: name.isEmpty ? (caller.isEmpty ? "raceTalk call" : caller) : name,
                                             handle: caller, type: 0)
    data.appName = "raceTalk"
    data.duration = 30000
    data.extra = ["call_id": p["call_id"] as? String ?? "", "extension": p["extension"] as? String ?? ""] as NSDictionary
    data.supportsDTMF = true
    data.supportsHolding = true
    data.audioSessionMode = "voiceChat"
    guard let plugin = SwiftFlutterCallkitIncomingPlugin.sharedInstance else { completion(); return }
    plugin.showCallkitIncoming(data, fromPushKit: true) { completion() }
  }
}
