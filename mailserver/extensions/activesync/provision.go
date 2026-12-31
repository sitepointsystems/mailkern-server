// SPDX-FileCopyrightText: 2026 SitePoint Systems ApS
// SPDX-License-Identifier: AGPL-3.0-only

package activesync

import (
	"crypto/hmac"
	"encoding/binary"
	"net/http"
	"strconv"
	"strings"
)

// The policy type ActiveSync 12.0 and later use ([MS-ASPROV] 2.2.2.42).
const policyType = "MS-EAS-Provisioning-WBXML"

// Provision statuses ([MS-ASPROV] 2.2.2.54).
const (
	provOK            = "1"
	provProtocolError = "2"
	provServerError   = "3"
	policyUnknownType = "3" // in Policy: the policy type is not known
)

// The global statuses commands answer for a device that has not finished Provision ([MS-ASCMD] 2.2.2).
const (
	statusServerErrorRetry     = "111"
	statusDeviceNotProvisioned = "142"
	statusInvalidPolicyKey     = "144"
)

// policyKey is the key for a mailbox's device at a stage of the handshake: "temporary", given with the policy, or
// "final", given once the device says it applied it. It is the HMAC of the mailbox, the device, the device's epoch
// and the stage under the secret. The epoch is drawn when the device starts Provision and kept in its state (#782),
// so removing the device from the list (devices.go) ends its key: it is asked to provision again and starts over. A
// device keeps its key otherwise until the secret (the service token) changes, and then provisions again. Zero is
// never a key.
func (h *Handler) policyKey(acc Account, deviceID, epoch, stage string) uint32 {
	k := binary.BigEndian.Uint32(h.mac("activesync-policy-key", acc.Mailbox.ID, strings.ToLower(deviceID), epoch, stage))
	if k == 0 {
		k = 1
	}
	return k
}

// provisioned reports whether the request carries the device's final policy key, and if not, the status to answer.
// A device that is not in the mailbox's state, or has no epoch (removed, or provisioned before #782), has no key.
func (h *Handler) provisioned(acc Account, req request) (bool, string) {
	if !req.HasKey {
		return false, statusDeviceNotProvisioned
	}
	epoch, err := h.epochOf(acc, req.DeviceID)
	if err != nil {
		h.log.Error("activesync device state could not be read", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		return false, statusServerErrorRetry
	}
	if epoch == "" {
		return false, statusInvalidPolicyKey
	}
	want := h.policyKey(acc, req.DeviceID, epoch, "final")
	var a, b [4]byte
	binary.BigEndian.PutUint32(a[:], want)
	binary.BigEndian.PutUint32(b[:], req.PolicyKey)
	if !hmac.Equal(a[:], b[:]) {
		return false, statusInvalidPolicyKey
	}
	return true, ""
}

// provision answers both steps of the handshake ([MS-ASPROV] 3.1.5.1): the device asks for the policy and is given
// it with a temporary key; it then says it applied it, naming that key, and is given the final key, which later
// commands carry. The policy asks for nothing (no device password, no encryption). The device is recorded in the
// mailbox's device state, with a device information block (Settings, 14.1 and later). A remote wipe is never asked for, so
// a RemoteWipe acknowledgement is a protocol error.
func (h *Handler) provision(acc Account, req request, in *Node) (*Node, int) {
	if in == nil || in.Name != "Provision:Provision" || in.Child("Provision:RemoteWipe") != nil {
		return E("Provision:Provision", T("Provision:Status", provProtocolError)), http.StatusOK
	}
	out := E("Provision:Provision")
	var set *Node
	if di := in.Child("Settings:DeviceInformation"); di != nil {
		status := provOK
		if set = di.Child("Settings:Set"); set == nil {
			status = provProtocolError
		}
		out.Children = append(out.Children, E("Settings:DeviceInformation", T("Settings:Status", status)))
	}
	policy := in.Child("Provision:Policies").Child("Provision:Policy")
	typ := policy.ChildText("Provision:PolicyType")
	sent := policy.ChildText("Provision:PolicyKey")
	// Step 1 draws the device's epoch, which ends every key it had; step 2 reads it.
	epoch, err := h.provisionDevice(acc, req, set, policy != nil && typ == policyType && sent == "")
	if err != nil {
		h.log.Error("activesync device state could not be stored", "account", acc.Address, "tenant", acc.Tenant, "error", err.Error())
		out.Children = append(out.Children, T("Provision:Status", provServerError))
		return out, http.StatusOK
	}
	if policy == nil {
		out.Children = append(out.Children, T("Provision:Status", provProtocolError))
		return out, http.StatusOK
	}
	out.Children = append(out.Children, T("Provision:Status", provOK))
	if typ != policyType {
		out.Children = append(out.Children, E("Provision:Policies", E("Provision:Policy",
			T("Provision:PolicyType", typ), T("Provision:Status", policyUnknownType))))
		return out, http.StatusOK
	}
	if sent == "" {
		// Step 1: the policy and a temporary key.
		temp := h.policyKey(acc, req.DeviceID, epoch, "temporary")
		out.Children = append(out.Children, E("Provision:Policies", E("Provision:Policy",
			T("Provision:PolicyType", policyType), T("Provision:Status", provOK),
			T("Provision:PolicyKey", strconv.FormatUint(uint64(temp), 10)),
			E("Provision:Data", provisionDoc()))))
		return out, http.StatusOK
	}
	// Step 2: the device names the temporary key and says how it applied the policy (1 applied, 2 partly, 3 not,
	// 4 managed elsewhere); with an empty policy every answer is good enough.
	key, err := strconv.ParseUint(sent, 10, 32)
	status := policy.ChildText("Provision:Status")
	if err != nil || epoch == "" || uint32(key) != h.policyKey(acc, req.DeviceID, epoch, "temporary") || len(status) != 1 || status < "1" || status > "4" {
		out.Children = append(out.Children, E("Provision:Policies", E("Provision:Policy",
			T("Provision:PolicyType", policyType), T("Provision:Status", "5")))) // 5: the policy key is wrong
		return out, http.StatusOK
	}
	final := h.policyKey(acc, req.DeviceID, epoch, "final")
	h.log.Info("activesync device provisioned", "account", acc.Address, "tenant", acc.Tenant, "device_type", req.DeviceType)
	out.Children = append(out.Children, E("Provision:Policies", E("Provision:Policy",
		T("Provision:PolicyType", policyType), T("Provision:Status", provOK),
		T("Provision:PolicyKey", strconv.FormatUint(uint64(final), 10)))))
	return out, http.StatusOK
}

// provisionDoc is a policy that asks for nothing ([MS-ASPROV] 2.2.2.27): no password, no encryption, everything
// allowed, no limits. An empty element means "not set".
func provisionDoc() *Node {
	set := func(pairs ...string) []*Node {
		var n []*Node
		for i := 0; i < len(pairs); i += 2 {
			n = append(n, T("Provision:"+pairs[i], pairs[i+1]))
		}
		return n
	}
	return E("Provision:EASProvisionDoc", set(
		"DevicePasswordEnabled", "0",
		"AlphanumericDevicePasswordRequired", "0",
		"PasswordRecoveryEnabled", "0",
		"RequireStorageCardEncryption", "0",
		"AttachmentsEnabled", "1",
		"MinDevicePasswordLength", "",
		"MaxInactivityTimeDeviceLock", "",
		"MaxDevicePasswordFailedAttempts", "",
		"MaxAttachmentSize", "",
		"AllowSimpleDevicePassword", "1",
		"DevicePasswordExpiration", "",
		"DevicePasswordHistory", "0",
		"AllowStorageCard", "1",
		"AllowCamera", "1",
		"RequireDeviceEncryption", "0",
		"AllowUnsignedApplications", "1",
		"AllowUnsignedInstallationPackages", "1",
		"MinDevicePasswordComplexCharacters", "1",
		"AllowWiFi", "1",
		"AllowTextMessaging", "1",
		"AllowPOPIMAPEmail", "1",
		"AllowBluetooth", "2",
		"AllowIrDA", "1",
		"RequireManualSyncWhenRoaming", "0",
		"AllowDesktopSync", "1",
		"MaxCalendarAgeFilter", "0",
		"AllowHTMLEmail", "1",
		"MaxEmailAgeFilter", "0",
		"MaxEmailBodyTruncationSize", "-1",
		"MaxEmailHTMLBodyTruncationSize", "-1",
		"RequireSignedSMIMEMessages", "0",
		"RequireEncryptedSMIMEMessages", "0",
		"RequireSignedSMIMEAlgorithm", "0",
		"RequireEncryptionSMIMEAlgorithm", "0",
		"AllowSMIMEEncryptionAlgorithmNegotiation", "2",
		"AllowSMIMESoftCerts", "1",
		"AllowBrowser", "1",
		"AllowConsumerEmail", "1",
		"AllowRemoteDesktop", "1",
		"AllowInternetSharing", "1",
	)...)
}
