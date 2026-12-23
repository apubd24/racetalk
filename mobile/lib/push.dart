import 'dart:async';
import 'dart:io' show Platform;
import 'dart:math';

import 'package:firebase_core/firebase_core.dart';
import 'package:firebase_messaging/firebase_messaging.dart';
import 'package:flutter/foundation.dart';
import 'package:flutter_callkit_incoming/entities/entities.dart';
import 'package:flutter_callkit_incoming/flutter_callkit_incoming.dart';

import 'api.dart';
import 'sip.dart';
import 'store.dart';

// Firebase settings come from the build (never from git):
//   flutter build apk --dart-define=FIREBASE_API_KEY=... --dart-define=FIREBASE_APP_ID=...
//     --dart-define=FIREBASE_SENDER_ID=... --dart-define=FIREBASE_PROJECT_ID=...
// Without them the app works as before, but rings only while it is open.
const _fbApiKey = String.fromEnvironment('FIREBASE_API_KEY');
const _fbAppId = String.fromEnvironment('FIREBASE_APP_ID');
const _fbSender = String.fromEnvironment('FIREBASE_SENDER_ID');
const _fbProject = String.fromEnvironment('FIREBASE_PROJECT_ID');

FirebaseOptions? firebaseOptions() => _fbApiKey.isEmpty || _fbAppId.isEmpty
    ? null
    : const FirebaseOptions(apiKey: _fbApiKey, appId: _fbAppId, messagingSenderId: _fbSender, projectId: _fbProject);

String _uuid() {
  final r = Random.secure(), b = List<int>.generate(16, (_) => r.nextInt(256));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  final h = b.map((x) => x.toRadixString(16).padLeft(2, '0')).join();
  return '${h.substring(0, 8)}-${h.substring(8, 12)}-${h.substring(12, 16)}-${h.substring(16, 20)}-${h.substring(20)}';
}

/// Shows the system incoming-call screen for a push. On Android this runs from the FCM
/// background handler, even when the app was closed. iOS shows CallKit natively from PushKit
/// (AppDelegate.swift), because iOS requires that inside the push callback.
Future<void> showIncomingCall(Map<String, dynamic> d) async {
  if (d['type'] != 'incoming_call') return;
  final sent = int.tryParse('${d['sent_at'] ?? 0}') ?? 0;
  if (sent > 0 && DateTime.now().millisecondsSinceEpoch ~/ 1000 - sent > 40) return; // stale push
  final caller = '${d['caller'] ?? ''}';
  final name = '${d['caller_name'] ?? ''}';
  await FlutterCallkitIncoming.showCallkitIncoming(CallKitParams(
    id: _uuid(),
    nameCaller: name.isNotEmpty ? name : (caller.isNotEmpty ? caller : 'raceTalk call'),
    handle: caller,
    appName: 'raceTalk',
    type: 0,
    duration: 30000,
    extra: {'call_id': d['call_id'], 'extension': d['extension']},
    android: const AndroidParams(
      isCustomNotification: true,
      isShowLogo: false,
      ringtonePath: 'system_ringtone_default',
      backgroundColor: '#1E5EFF',
      actionColor: '#2E7D32',
      textAccept: 'Answer',
      textDecline: 'Decline',
      incomingCallNotificationChannelName: 'Incoming calls',
      missedCallNotificationChannelName: 'Missed calls',
      isShowFullLockedScreen: true,
    ),
    ios: const IOSParams(handleType: 'number', supportsVideo: false, supportsDTMF: true, supportsHolding: true, audioSessionMode: 'voiceChat'),
  ));
}

@pragma('vm:entry-point')
Future<void> firebaseBackgroundHandler(RemoteMessage m) async {
  final o = firebaseOptions();
  if (o != null) await Firebase.initializeApp(options: o);
  await showIncomingCall(m.data);
}

/// Registers this phone for push wake-ups and connects the system call screen to the softphone.
///
/// Flow: the server pushes when a call rings this extension and the app has no SIP registration
/// (the app unregisters when it goes to the background). The phone shows the call screen; on
/// Answer the app registers over WSS, the server's dialplan sees the registration and sends the
/// INVITE, and the app answers it automatically. On Decline the server stops waiting.
class PushService {
  PushService(this.sip);
  final SipService sip;
  SipAccount? account;
  bool enabled = false;
  String? _callkitId, _callId;
  StreamSubscription<CallEvent?>? _events;

  Future<void> start(SipAccount a) async {
    account = a;
    sip.onIncoming = _onIncoming;
    sip.onEnded = _onEnded;
    _events ??= FlutterCallkitIncoming.onEvent.listen(_onEvent);
    try {
      if (Platform.isAndroid) {
        await FlutterCallkitIncoming.requestNotificationPermission({
          'title': 'Notifications',
          'rationaleMessagePermission': 'raceTalk needs notifications to show incoming calls.',
          'postNotificationMessageRequired': 'Allow notifications in Settings to receive calls when the app is closed.',
        });
        if (!(await FlutterCallkitIncoming.canUseFullScreenIntent())) {
          await FlutterCallkitIncoming.requestFullIntentPermission();
        }
        final o = firebaseOptions();
        if (o == null) return;
        if (Firebase.apps.isEmpty) await Firebase.initializeApp(options: o);
        FirebaseMessaging.onBackgroundMessage(firebaseBackgroundHandler);
        await FirebaseMessaging.instance.requestPermission();
        // Registration tokens (not the newer installation-id registration), because the server
        // sends with the FCM HTTP v1 "token" field.
        // ignore: deprecated_member_use
        final t = await FirebaseMessaging.instance.getToken();
        if (t != null) await _register('android', 'fcm', t);
        // ignore: deprecated_member_use
        FirebaseMessaging.instance.onTokenRefresh.listen((t) => _register('android', 'fcm', t));
      } else if (Platform.isIOS) {
        final t = await FlutterCallkitIncoming.getDevicePushTokenVoIP();
        if (t != null && t.isNotEmpty) await _register('ios', 'apns_voip', t);
      }
      // a call accepted on the call screen before the app was running
      for (final c in await FlutterCallkitIncoming.activeCalls()) {
        if (c.isAccepted) _accepted(c);
      }
    } catch (e) {
      debugPrint('push setup: $e');
    }
  }

  Future<void> _register(String platform, String kind, String token) async {
    final a = account;
    if (a == null) return;
    try {
      await Api(a.apiBase).registerPush(a.deviceKey, platform, kind, token);
      enabled = true;
    } catch (e) {
      debugPrint('push register: $e');
    }
  }

  Future<void> _callEvent(String event) async {
    final a = account, id = _callId;
    if (a == null || id == null) return;
    try {
      await Api(a.apiBase).post2('/public/v1/devices/call-event', {'call_id': id, 'event': event}, {'X-Device-Key': a.deviceKey});
    } catch (_) {}
  }

  void _accepted(CallKitParams p) {
    _callkitId = p.id;
    _callId = '${p.extra?['call_id'] ?? ''}';
    sip.autoAnswerUntil = DateTime.now().add(const Duration(seconds: 30));
    if (!sip.registered && account != null) sip.start(account!);
    _callEvent('answered');
  }

  Future<void> _onEvent(CallEvent? e) async {
    switch (e) {
      case CallEventActionDidUpdateDevicePushTokenVoip():
        final t = await FlutterCallkitIncoming.getDevicePushTokenVoIP();
        if (t != null && t.isNotEmpty) await _register('ios', 'apns_voip', t);
      case CallEventActionCallAccept(:final callKitParams):
        _accepted(callKitParams);
      case CallEventActionCallDecline(:final callKitParams):
        _callId = '${callKitParams.extra?['call_id'] ?? ''}';
        await _callEvent('declined');
        _callkitId = null;
      case CallEventActionCallEnded():
        if (sip.current != null) sip.hangup();
        _callkitId = null;
      default:
        break;
    }
  }

  // The SIP INVITE arrived: tell the call screen the call is connected.
  void _onIncoming() {
    final id = _callkitId;
    if (id != null) FlutterCallkitIncoming.setCallConnected(id);
  }

  void _onEnded() {
    final id = _callkitId;
    if (id != null) FlutterCallkitIncoming.endCall(id);
    _callkitId = null;
  }
}
