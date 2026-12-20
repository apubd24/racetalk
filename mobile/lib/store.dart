import 'dart:convert';

import 'package:flutter_secure_storage/flutter_secure_storage.dart';

/// SIP credentials for this phone, as returned by QR provisioning.
class SipAccount {
  final String username, password, domain, wssUrl, realm, extension, displayName;
  final String apiBase, deviceKey;

  SipAccount({
    required this.username,
    required this.password,
    required this.domain,
    required this.wssUrl,
    required this.realm,
    required this.extension,
    required this.displayName,
    required this.apiBase,
    required this.deviceKey,
  });

  factory SipAccount.fromProvision(Map<String, dynamic> body, String apiBase) {
    final s = body['sip'] as Map<String, dynamic>;
    return SipAccount(
      username: s['username'] as String,
      password: s['password'] as String,
      domain: s['domain'] as String,
      wssUrl: s['wss_url'] as String,
      realm: (s['realm'] ?? 'racetalk') as String,
      extension: s['extension'] as String,
      displayName: (s['display_name'] ?? '') as String,
      apiBase: apiBase,
      deviceKey: body['device_key'] as String,
    );
  }

  Map<String, dynamic> toJson() => {
        'username': username,
        'password': password,
        'domain': domain,
        'wss_url': wssUrl,
        'realm': realm,
        'extension': extension,
        'display_name': displayName,
        'api_base': apiBase,
        'device_key': deviceKey,
      };

  factory SipAccount.fromJson(Map<String, dynamic> j) => SipAccount(
        username: j['username'],
        password: j['password'],
        domain: j['domain'],
        wssUrl: j['wss_url'],
        realm: j['realm'],
        extension: j['extension'],
        displayName: j['display_name'],
        apiBase: j['api_base'],
        deviceKey: j['device_key'],
      );
}

/// Owner/admin session for the account screens.
class OwnerSession {
  final String apiBase, accessToken, refreshToken, name;
  OwnerSession(this.apiBase, this.accessToken, this.refreshToken, this.name);
  Map<String, dynamic> toJson() => {'api': apiBase, 'at': accessToken, 'rt': refreshToken, 'name': name};
  factory OwnerSession.fromJson(Map<String, dynamic> j) => OwnerSession(j['api'], j['at'], j['rt'], j['name'] ?? '');
}

/// Everything secret lives in the platform keystore (Android Keystore / iOS Keychain).
class Store {
  static const _s = FlutterSecureStorage(aOptions: AndroidOptions(encryptedSharedPreferences: true));

  static Future<SipAccount?> sip() async {
    final v = await _s.read(key: 'sip');
    return v == null ? null : SipAccount.fromJson(jsonDecode(v));
  }

  static Future<void> saveSip(SipAccount a) => _s.write(key: 'sip', value: jsonEncode(a.toJson()));
  static Future<void> clearSip() => _s.delete(key: 'sip');

  static Future<OwnerSession?> owner() async {
    final v = await _s.read(key: 'owner');
    return v == null ? null : OwnerSession.fromJson(jsonDecode(v));
  }

  static Future<void> saveOwner(OwnerSession o) => _s.write(key: 'owner', value: jsonEncode(o.toJson()));
  static Future<void> clearOwner() => _s.delete(key: 'owner');
}
