# raceTalk mobile (Android + iOS)

One Flutter app with two parts:

- **Phone**: scan the QR from the portal (Extensions → App QR) and this phone becomes that
  extension. It registers over WSS to the Kamailio edge (`sip_ua` + `flutter_webrtc`), with dial
  pad, incoming/outgoing calls, mute, hold and DTMF. SIP credentials live only in the Android
  Keystore / iOS Keychain; they are never typed, emailed or sent by SMS.
- **Account**: the owner signs in with their portal login to see wallet and minutes, top up
  (bKash / card via the payment page), buy minute packs, switch agents on/off, start/pause
  campaigns and see recent calls.

```
flutter pub get
flutter analyze        # clean
flutter test           # QR parsing + money formatting
flutter run            # device or emulator
```

## Still to do before store release (needs owner accounts/keys)

1. **Push for incoming calls when the app is closed** is built (v1.2.0, `lib/push.dart`,
   `ios/Runner/AppDelegate.swift`). To turn it on:
   - Android: create a Firebase project, add the Android app (`com.racetalk.racetalk`), then build
     with `--dart-define=FIREBASE_API_KEY=… --dart-define=FIREBASE_APP_ID=…
     --dart-define=FIREBASE_SENDER_ID=… --dart-define=FIREBASE_PROJECT_ID=…` (no
     `google-services.json` in git). Put the Firebase service account JSON in Global Admin >
     Mobile push.
   - iOS: in Xcode enable the Push Notifications capability and Background Modes (Voice over IP,
     already in Info.plist). Create an APNs auth key (.p8) and enter it with Team ID, Key ID and
     bundle id in Global Admin > Mobile push.
   - How it works: with push set up, the app unregisters SIP when it goes to the background. A call
     to the extension makes the server push; the phone shows the system call screen; Answer
     registers SIP and the call is answered automatically; Decline tells the server to stop waiting.
   - Native builds were not compiled in the Claude environment (no Android SDK or Xcode there);
     `flutter analyze` and `flutter test` pass.
2. **App identity**: bundle id `com.racetalk.racetalk` (change if you prefer), icons, signing keys
   (Play Console upload key, Apple distribution certificate). Store listings and privacy labels.
3. **Real-device call tests** against staging (WSS through Kamailio + rtpengine): audio both ways,
   Bluetooth, network switch Wi-Fi ↔ 4G, 30-minute call.
