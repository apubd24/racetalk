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

1. **Push for incoming calls when the app is closed.** The API already stores each install's push
   token (`POST /public/v1/devices/push`, keyed by the device key from QR setup). Add Firebase
   (`google-services.json`, `GoogleService-Info.plist`), `firebase_messaging` on Android and
   PushKit + CallKit (`flutter_callkit_incoming`) on iOS, then the push sender in the API.
2. **App identity**: bundle id `com.racetalk.racetalk` (change if you prefer), icons, signing keys
   (Play Console upload key, Apple distribution certificate). Store listings and privacy labels.
3. **Real-device call tests** against staging (WSS through Kamailio + rtpengine): audio both ways,
   Bluetooth, network switch Wi-Fi ↔ 4G, 30-minute call.
