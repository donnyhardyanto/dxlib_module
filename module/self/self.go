// Package self holds the handlers of the signed-in user: the sign-in and the sign-out, the session with its privileges
// and its menu, the profile and the password, and the middleware that checks the session and the privilege of a request.
//
// The session has the menu of the user in menu_tree_root. The menu decides only what is shown. The protection is the
// privilege check of the endpoint: an endpoint without privileges is open to each signed-in user, in the menu or not.
//
// During maintenance only a user with the privilege to set the mode gets through. When the global store does not give the
// mode, a request goes on as in normal mode, with a warning in the log; RefuseWhenSystemModeUnknown refuses it.
package self

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/donnyhardyanto/dxlib"
	"github.com/donnyhardyanto/dxlib/captcha"
	"github.com/donnyhardyanto/dxlib/configuration"
	"github.com/donnyhardyanto/dxlib/databases"
	"github.com/donnyhardyanto/dxlib/databases/db"
	"github.com/donnyhardyanto/dxlib/endpoint_rate_limiter"
	"github.com/donnyhardyanto/dxlib/errors"
	"github.com/donnyhardyanto/dxlib/log"
	"github.com/donnyhardyanto/dxlib/redis"
	"github.com/donnyhardyanto/dxlib_module/v2/module/push_notification"

	"github.com/donnyhardyanto/dxlib/api"
	dxlibModule "github.com/donnyhardyanto/dxlib/module"
	"github.com/donnyhardyanto/dxlib/utils"
	"github.com/donnyhardyanto/dxlib/utils/crypto/datablock"
	"github.com/donnyhardyanto/dxlib/utils/crypto/x25519"
	utilsJSON "github.com/donnyhardyanto/dxlib/utils/json"
	"github.com/donnyhardyanto/dxlib/utils/lv"
	"github.com/donnyhardyanto/dxlib_module/v2/base"
	"github.com/donnyhardyanto/dxlib_module/v2/lib"
	"github.com/donnyhardyanto/dxlib_module/v2/module/user_management"
	"github.com/google/uuid"
)

const (
	ErrorConfigSystemSessionsNotFound = "SHOULD_NOT_HAPPEN:CONFIG_SYSTEM_SESSIONS_NOT_FOUND"
	ErrorSystemUnderMaintenance       = "NOT_ERROR:SYSTEM_UNDER_MAINTENANCE"
)

type DxmSelf struct {
	dxlibModule.DXModule
	UserOrganizationMembershipType        user_management.UserOrganizationMembershipType
	Avatar                                *lib.ImageObjectStorage
	GlobalStoreRedis                      *redis.DXRedis
	KeyGlobalStoreSystem                  string
	KeyGlobalStoreSystemMode              string
	ValueGlobalStoreSystemModeMaintenance string
	ValueGlobalStoreSystemModeNormal      string
	// RefuseWhenSystemModeUnknown makes the middleware and the sign-in handlers answer 503 SYSTEM_MODE_UNKNOWN while
	// the global store does not give the mode of the system. When it is false, the default, such a request goes on as in
	// normal mode, and the log has a warning.
	RefuseWhenSystemModeUnknown bool
	// RefuseUntilPasswordChanged makes the middleware answer 403 PASSWORD_CHANGE_REQUIRED on each endpoint with a
	// privilege to a user whose must_change_password is set, until the user has a new password. Such a user can sign in,
	// and an endpoint without a privilege stays open: a service that sets it gives the change of the own password no
	// privilege, or the user cannot get out. The table of the users must have the column: when it does not say true or
	// false, there is no session, with 503. When the setting is false, the default, the user works on.
	RefuseUntilPasswordChanged   bool
	OnSystemSetToModeMaintenance func(ctx context.Context, l *log.DXLog) (err error)
	OnSystemSetToModeNormal      func(ctx context.Context, l *log.DXLog) (err error)
	OnInitialize                 func(s *DxmSelf) (err error)
	OnAuthenticateUser           func(aepr *api.DXAPIEndPointRequest, loginId string, password string, organizationUid string) (isSuccess bool, user utils.JSON, organization utils.JSON, err error)
	OnCreateSessionObject        func(aepr *api.DXAPIEndPointRequest, user utils.JSON, organization utils.JSON, originalSessionObject utils.JSON) (newSessionObject utils.JSON, err error)
}

func (s *DxmSelf) Init(databaseNameId string) {
	s.DatabaseNameId = databaseNameId
	// Initialize rate limiter with a Redis client from your existing ModuleUserManagement
	if s.OnInitialize != nil {
		err := s.OnInitialize(s)
		if err != nil {
			slog.Error("initialization failed", slog.Any("error", err))
			os.Exit(1)
		}
	}
}

/*
  - Hash password
    Stored Data Format:
    	LV(LV(SALT),LV(SALT_METHOD),LV(HASHED_PASSWORD_BLOCK)).HEX_STRING
    	HASHED_PASSWORD_BLOCK = HASH(SALT_METHOD,PASSWORD_BLOCK)
    	PASSWORD_BLOCK=APPEND(SALT,SALT_METHOD,PASSWORD)
    	SALT_METHOD=1:SHA512,2:bcrypt
*/

// withoutPasswordIsWrong turns the error of a user who has no password into the result of a wrong password, so that both
// get the same answer. A user who signs in only with a provider or a passkey has none.
func withoutPasswordIsWrong(isRight bool, err error) (bool, error) {
	if errors.Is(err, user_management.ErrUserPasswordNotFound) {
		return false, nil
	}
	return isRight, err
}

// sessionPasswordId is the field of a session with the id of the user's password when the session was made. A session
// whose id is below the one of the user's password now was made with an earlier password, and ends at its next reload.
const sessionPasswordId = "user_password_id"

// passwordIdUnknown is the id for a sign-in whose password OnAuthenticateUser checked, and for a session without
// sessionPasswordId, which an earlier version of this module made.
const passwordIdUnknown = int64(-1)

func passwordIdOfSession(sessionObject utils.JSON) int64 {
	switch id := sessionObject[sessionPasswordId].(type) {
	case float64:
		return int64(id)
	case int64:
		return id
	default:
		return passwordIdUnknown
	}
}

// sessionMustChangePassword is the field of a session with must_change_password of the user's row. The user in the session
// can come from OnAuthenticateUser, without that column.
const sessionMustChangePassword = "user_must_change_password"

const mustChangePasswordColumn = "must_change_password"

// readMustChangePassword reads must_change_password of a user. dxlib gives a boolean column as a number or a text for a
// database without a boolean type, and JSON makes a float64 of a number. NULL is false.
func readMustChangePassword(user utils.JSON) (bool, error) {
	value, isThere := user[mustChangePasswordColumn]
	if isThere && value == nil {
		return false, nil
	}
	if number, ok := value.(float64); ok {
		return number != 0, nil
	}
	mustChange, err := utils.ConvertToBoolFromKV(user, mustChangePasswordColumn)
	return mustChange, errors.Wrapf(err, "%s of the user does not say true or false", mustChangePasswordColumn)
}

// setMustChangePassword puts the mark of the user's row in the session. A row that does not say it is an error only with
// RefuseUntilPasswordChanged; without it the session has no mark.
func (s *DxmSelf) setMustChangePassword(sessionObject, userRow utils.JSON) error {
	mustChange, err := readMustChangePassword(userRow)
	if err == nil {
		sessionObject[sessionMustChangePassword] = mustChange
		return nil
	}
	if s.RefuseUntilPasswordChanged {
		return err
	}
	return nil
}

func mustChangePassword(sessionObject utils.JSON) (bool, error) {
	if mustChange, isKnown := sessionObject[sessionMustChangePassword].(bool); isKnown {
		return mustChange, nil
	}
	// The session has no mark: an earlier version of this module made it, or the setting was off and the row did not say it
	user, _ := sessionObject["user"].(utils.JSON)
	if _, isThere := user[mustChangePasswordColumn]; !isThere {
		return false, nil
	}
	return readMustChangePassword(user)
}

// verifyPassword checks the password of a user who signs in. passwordId is read before the check, so it is never the id
// of a password that is newer than the one that was checked.
func verifyPassword(aepr *api.DXAPIEndPointRequest, userId int64, password string) (isRight bool, passwordId int64, err error) {
	um := &user_management.ModuleUserManagement
	passwordId, err = um.UserPasswordId(aepr.Context, &aepr.Log, userId)
	if err != nil {
		return false, 0, err
	}
	isRight, err = withoutPasswordIsWrong(um.UserPasswordVerify(aepr.Context, &aepr.Log, userId, password))
	return isRight, passwordId, err
}

// refusePublicKey answers 400 for a public key of the client that is not hexadecimal or not a key.
func refusePublicKey(aepr *api.DXAPIEndPointRequest, name string, cause error) error {
	return aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "INVALID_PUBLIC_KEY", "INVALID_PUBLIC_KEY:%s:%v", name, cause)
}

// loadedConfiguration is the data of a configuration that the service has loaded.
func loadedConfiguration(name string) (utils.JSON, error) {
	c := configuration.Manager.Configurations[name]
	if c == nil || c.Data == nil {
		return nil, errors.Errorf("CONFIGURATION_NOT_LOADED:%s: load it before the service takes requests", name)
	}
	return *c.Data, nil
}

func (s *DxmSelf) SelfPrelogin(aepr *api.DXAPIEndPointRequest) (err error) {
	_, edA0PublicKeyAsHexString, err := aepr.GetParameterValueAsString("a0")
	if err != nil {
		return err
	}

	_, ecdhA1PublicKeyAsHexString, err := aepr.GetParameterValueAsString("a1")
	if err != nil {
		return err
	}
	_, ecdhA2PublicKeyAsHexString, err := aepr.GetParameterValueAsString("a2")
	if err != nil {
		return err
	}

	if edA0PublicKeyAsHexString == "" {
		return aepr.WriteResponseAndNewErrorf(400, "", "PARAMETER_IS_EMPTY:ED_A0_PUBLIC_KEY")
	}
	if ecdhA1PublicKeyAsHexString == "" {
		return aepr.WriteResponseAndNewErrorf(400, "", "PARAMETER_IS_EMPTY:ECDH_A1_PUBLIC_KEY")
	}
	if ecdhA2PublicKeyAsHexString == "" {
		return aepr.WriteResponseAndNewErrorf(400, "", "PARAMETER_IS_EMPTY:ECDH_A2_PUBLIC_KEY")
	}

	ecdhA1PublicKeyAsBytes, err := hex.DecodeString(ecdhA1PublicKeyAsHexString)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A1_PUBLIC_KEY", err)
	}
	ecdhA2PublicKeyAsByes, err := hex.DecodeString(ecdhA2PublicKeyAsHexString)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A2_PUBLIC_KEY", err)
	}

	edB0PublicKeyAsBytes, edB0PrivateKeyAsBytes, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	ecdhB1PublicKeyAsBytes, ecdhB1PrivateKeyAsBytes, err := x25519.GenerateKeyPair()
	if err != nil {
		return err
	}
	ecdhB2PublicKeyAsBytes, ecdhB2PrivateKeyAsBytes, err := x25519.GenerateKeyPair()
	if err != nil {
		return err
	}
	edB0PublicKeyAsHexString := hex.EncodeToString(edB0PublicKeyAsBytes[:])
	edB0PrivateKeyAsHexString := hex.EncodeToString(edB0PrivateKeyAsBytes[:])
	ecdhB1PublicKeyAsHexString := hex.EncodeToString(ecdhB1PublicKeyAsBytes[:])
	ecdhB1PrivateKeyAsHexString := hex.EncodeToString(ecdhB1PrivateKeyAsBytes[:])
	ecdhB2PublicKeyAsHexString := hex.EncodeToString(ecdhB2PublicKeyAsBytes[:])
	ecdhB2PrivateKeyAsHexString := hex.EncodeToString(ecdhB2PrivateKeyAsBytes[:])

	sharedKey1AsBytes, err := x25519.ComputeSharedSecret(ecdhB1PrivateKeyAsBytes[:], ecdhA1PublicKeyAsBytes)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A1_PUBLIC_KEY", err)
	}
	sharedKey1AsHexString := hex.EncodeToString(sharedKey1AsBytes)

	sharedKey2AsBytes, err := x25519.ComputeSharedSecret(ecdhB2PrivateKeyAsBytes[:], ecdhA2PublicKeyAsByes)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A2_PUBLIC_KEY", err)
	}
	sharedKey2AsHexString := hex.EncodeToString(sharedKey2AsBytes)

	uuidA, err := uuid.NewV7()
	if err != nil {
		return err
	}
	preKeyString := "PREKEY_" + uuidA.String()

	configSystem, err := loadedConfiguration("system")
	if err != nil {
		return err
	}
	configSystemSession, ok := configSystem["sessions"].(utils.JSON)
	if !ok {
		return errors.New(ErrorConfigSystemSessionsNotFound)
	}
	preKeyTTLAsInt, ok := configSystemSession["prekey_ttl_in_seconds"].(int)
	if !ok {
		return errors.New("SHOULD_NOT_HAPPEN:SESSIONS_PREKEY_TTL_SECOND_NOT_FOUND_OR_NOT_INT")
	}

	preKeyTTLAsDuration := time.Duration(preKeyTTLAsInt) * time.Second
	err = user_management.ModuleUserManagement.PreKeyRedis.Set(aepr.Context, preKeyString, utils.JSON{
		"shared_key_1":   sharedKey1AsHexString,
		"shared_key_2":   sharedKey2AsHexString,
		"a0_public_key":  edA0PublicKeyAsHexString,
		"a1_public_key":  ecdhA1PublicKeyAsHexString,
		"a2_public_key":  ecdhA2PublicKeyAsHexString,
		"b0_public_key":  edB0PublicKeyAsHexString,
		"b0_private_key": edB0PrivateKeyAsHexString,
		"b1_public_key":  ecdhB1PublicKeyAsHexString,
		"b1_private_key": ecdhB1PrivateKeyAsHexString,
		"b2_public_key":  ecdhB2PublicKeyAsHexString,
		"b2_private_key": ecdhB2PrivateKeyAsHexString,
	}, preKeyTTLAsDuration)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"i":  preKeyString,
		"b0": edB0PublicKeyAsHexString,
		"b1": ecdhB1PublicKeyAsHexString,
		"b2": ecdhB2PublicKeyAsHexString,
	})
	return nil
}

func (s *DxmSelf) SelfPreloginCaptcha(aepr *api.DXAPIEndPointRequest) (err error) {
	_, edA0PublicKeyAsHexString, err := aepr.GetParameterValueAsString("a0")
	if err != nil {
		return err
	}

	_, ecdhA1PublicKeyAsHexString, err := aepr.GetParameterValueAsString("a1")
	if err != nil {
		return err
	}
	_, ecdhA2PublicKeyAsHexString, err := aepr.GetParameterValueAsString("a2")
	if err != nil {
		return err
	}

	if edA0PublicKeyAsHexString == "" {
		return aepr.WriteResponseAndNewErrorf(400, "", "PARAMETER_IS_EMPTY:ED_A0_PUBLIC_KEY")
	}
	if ecdhA1PublicKeyAsHexString == "" {
		return aepr.WriteResponseAndNewErrorf(400, "", "PARAMETER_IS_EMPTY:ECDH_A1_PUBLIC_KEY")
	}
	if ecdhA2PublicKeyAsHexString == "" {
		return aepr.WriteResponseAndNewErrorf(400, "", "PARAMETER_IS_EMPTY:ECDH_A2_PUBLIC_KEY")
	}

	ecdhA1PublicKeyAsBytes, err := hex.DecodeString(ecdhA1PublicKeyAsHexString)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A1_PUBLIC_KEY", err)
	}
	ecdhA2PublicKeyAsByes, err := hex.DecodeString(ecdhA2PublicKeyAsHexString)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A2_PUBLIC_KEY", err)
	}

	edB0PublicKeyAsBytes, edB0PrivateKeyAsBytes, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	ecdhB1PublicKeyAsBytes, ecdhB1PrivateKeyAsBytes, err := x25519.GenerateKeyPair()
	if err != nil {
		return err
	}
	ecdhB2PublicKeyAsBytes, ecdhB2PrivateKeyAsBytes, err := x25519.GenerateKeyPair()
	if err != nil {
		return err
	}
	edB0PublicKeyAsHexString := hex.EncodeToString(edB0PublicKeyAsBytes[:])
	edB0PrivateKeyAsHexString := hex.EncodeToString(edB0PrivateKeyAsBytes[:])
	ecdhB1PublicKeyAsHexString := hex.EncodeToString(ecdhB1PublicKeyAsBytes[:])
	ecdhB1PrivateKeyAsHexString := hex.EncodeToString(ecdhB1PrivateKeyAsBytes[:])
	ecdhB2PublicKeyAsHexString := hex.EncodeToString(ecdhB2PublicKeyAsBytes[:])
	ecdhB2PrivateKeyAsHexString := hex.EncodeToString(ecdhB2PrivateKeyAsBytes[:])

	sharedKey1AsBytes, err := x25519.ComputeSharedSecret(ecdhB1PrivateKeyAsBytes[:], ecdhA1PublicKeyAsBytes)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A1_PUBLIC_KEY", err)
	}
	sharedKey1AsHexString := hex.EncodeToString(sharedKey1AsBytes)

	sharedKey2AsBytes, err := x25519.ComputeSharedSecret(ecdhB2PrivateKeyAsBytes[:], ecdhA2PublicKeyAsByes)
	if err != nil {
		return refusePublicKey(aepr, "ECDH_A2_PUBLIC_KEY", err)
	}
	sharedKey2AsHexString := hex.EncodeToString(sharedKey2AsBytes)

	c := captcha.NewCaptcha()
	captchaID, captchaText := c.GenerateID()

	uuidA, err := uuid.NewV7()
	if err != nil {
		return err
	}
	preKeyString := "PREKEY_" + uuidA.String()

	configSystem, err := loadedConfiguration("system")
	if err != nil {
		return err
	}
	configSystemSession, ok := configSystem["sessions"].(utils.JSON)
	if !ok {
		return errors.New(ErrorConfigSystemSessionsNotFound)
	}
	preKeyTTLAsInt, ok := configSystemSession["prekey_ttl_captcha_in_seconds"].(int)
	if !ok {
		return errors.New("SHOULD_NOT_HAPPEN:SESSIONS_PREKEY_TTL_SECOND_CAPTCHA_NOT_FOUND_OR_NOT_INT")
	}

	preKeyTTLAsDuration := time.Duration(preKeyTTLAsInt) * time.Second
	err = user_management.ModuleUserManagement.PreKeyRedis.Set(aepr.Context, preKeyString, utils.JSON{
		"captcha_id":     captchaID,
		"captcha_text":   captchaText,
		"shared_key_1":   sharedKey1AsHexString,
		"shared_key_2":   sharedKey2AsHexString,
		"a0_public_key":  edA0PublicKeyAsHexString,
		"a1_public_key":  ecdhA1PublicKeyAsHexString,
		"a2_public_key":  ecdhA2PublicKeyAsHexString,
		"b0_public_key":  edB0PublicKeyAsHexString,
		"b0_private_key": edB0PrivateKeyAsHexString,
		"b1_public_key":  ecdhB1PublicKeyAsHexString,
		"b1_private_key": ecdhB1PrivateKeyAsHexString,
		"b2_public_key":  ecdhB2PublicKeyAsHexString,
		"b2_private_key": ecdhB2PrivateKeyAsHexString,
	}, preKeyTTLAsDuration)
	if err != nil {
		return err
	}

	r := utils.JSON{
		"i":  preKeyString,
		"b0": edB0PublicKeyAsHexString,
		"b1": ecdhB1PublicKeyAsHexString,
		"b2": ecdhB2PublicKeyAsHexString,
		"c1": captchaID,
		"d1": preKeyTTLAsInt,
	}

	// Include captcha text in debug mode for easier testing
	if dxlib.IsDebug {
		r["c2"] = captchaText
	}

	rAsBytes, err := json.Marshal(r)
	if err != nil {
		return err
	}
	xVarHeaderValue := string(rAsBytes)

	img, err := c.GenerateImage(captchaText)
	if err != nil {
		return err
	}
	aepr.WriteResponseAsBytes(http.StatusOK, map[string]string{
		"X-Var":               xVarHeaderValue,
		"Content-Type":        "image/png",
		"Content-Length":      strconv.Itoa(len(img)),
		"Content-Disposition": `attachment; filename="captcha.png"`,
	}, img)
	return nil
}

func isMenuItemExists(menu []utils.JSON, aMenuItem utils.JSON) bool {
	aMenuItemId := aMenuItem["id"]
	for _, item := range menu {
		if item["id"] == aMenuItemId {
			return true
		}
	}
	return false
}

func (s *DxmSelf) menuItemCheckParentMenuRecursively(ctx context.Context, l *log.DXLog, menuitem utils.JSON, menu *[]utils.JSON) error {
	if menuitem == nil {
		return nil
	}
	parentId := menuitem["parent_id"]
	if parentId != nil {
		_, parentMenuItem, err := user_management.ModuleUserManagement.MenuItem.SelectOne(ctx, l, nil, utils.JSON{
			"id": parentId,
		}, nil, db.DXDatabaseTableFieldsOrderBy{"id": "ASC"})
		if err != nil {
			return err
		}
		if parentMenuItem != nil {
			isMenuItemExists := isMenuItemExists(*menu, parentMenuItem)
			if !isMenuItemExists {
				err = s.menuItemCheckParentMenuRecursively(ctx, l, parentMenuItem, menu)
				if err != nil {
					return err
				}
			}
		}
	}
	return nil
}

type MenuItem struct {
	ID       int64       // Assuming ID is of type int64
	ParentID *int64      // Assuming ParentID is a pointer to int64 to allow nil
	Data     utils.JSON  // Any additional data for the menu item
	Children []*MenuItem // Children menu items
}

// menuEntry is a row of menu_item whose id and item_index are read.
type menuEntry struct {
	id, index int64
	item      utils.JSON
}

// fetchMenuTree gives the menu of a user who has these privileges. Each level is a list, sorted by item_index and then
// by id, and an empty level is an empty list.
//
// An item is in the menu when the user has its privilege, or when an item below it is in the menu. So an item without a
// privilege is there only for the items below it. The menu decides only what is shown: the privilege check of the endpoint
// is the protection.
func (s *DxmSelf) fetchMenuTree(ctx context.Context, l *log.DXLog, userEffectivePrivilegeIds map[string]int64) ([]*utils.JSON, error) {
	_, menuItems, err := user_management.ModuleUserManagement.MenuItem.Select(ctx, l, nil, nil, nil, db.DXDatabaseTableFieldsOrderBy{"id": "ASC"}, nil, nil)
	if err != nil {
		return nil, err
	}
	menu, leftOut := buildMenu(menuItems, slices.Collect(maps.Values(userEffectivePrivilegeIds)))
	if len(leftOut) > 0 {
		l.Warnf("The menu leaves out %d rows of menu_item, correct or delete them: %s", len(leftOut), strings.Join(leftOut, "; "))
	}
	return menu, nil
}

// buildMenu makes the menu of fetchMenuTree from the rows of menu_item. A fault in a row must not stop a sign-in: the
// row and the rows below it are not in the menu, and leftOut has the id and the reason of each.
func buildMenu(menuItems []utils.JSON, privilegeIds []int64) (menu []*utils.JSON, leftOut []string) {
	ids := map[int64]bool{}
	for _, item := range menuItems {
		if id, ok := item["id"].(int64); ok {
			ids[id] = true
		}
	}

	var top []menuEntry
	children := map[int64][]menuEntry{}
	parentOf := map[int64]int64{} // of the rows that are in children
	for _, item := range menuItems {
		id, idOk := item["id"].(int64)
		index, indexOk := item["item_index"].(int64)
		parentId, parentOk := item["parent_id"].(int64)
		row := menuEntry{id: id, index: index, item: item}
		switch {
		case !idOk:
			leftOut = append(leftOut, fmt.Sprintf("%v (its id is not an integer)", item["id"]))
		case item["item_index"] == nil:
			leftOut = append(leftOut, fmt.Sprintf("%d (it has no item_index)", id))
		case !indexOk:
			leftOut = append(leftOut, fmt.Sprintf("%d (its item_index %v is not an integer)", id, item["item_index"]))
		case item["parent_id"] == nil:
			top = append(top, row)
		case !parentOk:
			leftOut = append(leftOut, fmt.Sprintf("%d (its parent_id %v is not an integer)", id, item["parent_id"]))
		case !ids[parentId]:
			leftOut = append(leftOut, fmt.Sprintf("%d (its parent %d is deleted or does not exist)", id, parentId))
		default:
			children[parentId] = append(children[parentId], row)
			parentOf[id] = parentId
		}
	}

	// The rows are read from the top down, so a row whose parents form a circle is never reached.
	reached := map[int64]bool{}
	var shown func(level []menuEntry) []*utils.JSON
	shown = func(level []menuEntry) []*utils.JSON {
		slices.SortFunc(level, func(a, b menuEntry) int {
			return cmp.Or(cmp.Compare(a.index, b.index), cmp.Compare(a.id, b.id))
		})
		items := make([]*utils.JSON, 0, len(level)) // never nil, which JSON writes as null
		for _, row := range level {
			reached[row.id] = true
			below := shown(children[row.id])
			privilegeId, ok := row.item["privilege_id"].(int64)
			if len(below) == 0 && (!ok || !slices.Contains(privilegeIds, privilegeId)) {
				continue
			}
			row.item["allowed"] = true
			row.item["children"] = below
			items = append(items, &row.item)
		}
		return items
	}
	menu = shown(top)

	for _, id := range slices.Sorted(maps.Keys(parentOf)) {
		switch {
		case reached[id]:
		case isItsOwnAncestor(id, parentOf):
			leftOut = append(leftOut, fmt.Sprintf("%d (its parents form a circle)", id))
		default:
			leftOut = append(leftOut, fmt.Sprintf("%d (its parent %d is left out)", id, parentOf[id]))
		}
	}
	return menu, leftOut
}

// isItsOwnAncestor tells whether the parents of a row lead back to the row.
func isItsOwnAncestor(id int64, parentOf map[int64]int64) bool {
	seen := map[int64]bool{}
	for parent, ok := parentOf[id]; ok && !seen[parent]; parent, ok = parentOf[parent] {
		if parent == id {
			return true
		}
		seen[parent] = true
	}
	return false
}

func (s *DxmSelf) SelfConfiguration(aepr *api.DXAPIEndPointRequest) (err error) {
	_, preKeyIndex, err := aepr.GetParameterValueAsString("i")
	if err != nil {
		return err
	}
	_, dataAsHexString, err := aepr.GetParameterValueAsString("d")
	if err != nil {
		return err
	}

	lvPayloadElements, sharedKey2AsBytes, edB0PrivateKeyAsBytes, err := user_management.ModuleUserManagement.PreKeyUnpack(aepr.Context, preKeyIndex, dataAsHexString)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "UNPACK_ERROR:%v", err.Error())
	}
	if len(lvPayloadElements) < 1 {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "", "PAYLOAD_LESS_THAN_ONE")
	}

	lvMobileAppNameId := lvPayloadElements[0]

	configExternalSystem, err := loadedConfiguration("external_system")
	if err != nil {
		return err
	}
	mobileAppConfiguration, ok := configExternalSystem["MOBILE_APP1"].(utils.JSON)
	if !ok {
		return errors.Errorf("GET_CONFIGURATION:MOBILE_APP_CONFIG_NOT_FOUND")
	}
	apiKeyGoogleMap, ok := mobileAppConfiguration["api_key_google_map"].(string)
	if !ok {
		return errors.Errorf("GET_CONFIGURATION:MOBILE_APP_API_KEY_GOOGLE_MAP_CONFIG_NOT_FOUND")
	}
	apiKeyFirebase, ok := mobileAppConfiguration["api_key_firebase"].(string)
	if !ok {
		return errors.Errorf("GET_CONFIGURATION:MOBILE_APP_API_KEY_FIREBASE_CONFIG_NOT_FOUND")
	}
	lvAPIKeyGoogleMap, err := lv.NewLV([]byte(apiKeyGoogleMap))
	if err != nil {
		return err
	}
	lvAPIKeyFirebase, err := lv.NewLV([]byte(apiKeyFirebase))
	if err != nil {
		return err
	}

	dataBlockEnvelopeAsHexString, err := datablock.PackLVPayload(preKeyIndex, edB0PrivateKeyAsBytes,
		sharedKey2AsBytes, lvMobileAppNameId, lvAPIKeyGoogleMap, lvAPIKeyFirebase)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"d": dataBlockEnvelopeAsHexString,
	})
	return err
}

func (s *DxmSelf) SelfLogin(aepr *api.DXAPIEndPointRequest) (err error) {
	_, preKeyIndex, err := aepr.GetParameterValueAsString("i")
	if err != nil {
		return err
	}
	_, dataAsHexString, err := aepr.GetParameterValueAsString("d")
	if err != nil {
		return err
	}

	if api.OnE2EEPrekeyUnPack == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "NOT_IMPLEMENTED", "NOT_IMPLEMENTED:OnE2EEPrekeyUnPack_IS_NIL:%v", aepr.EndPoint.EndPointType)
	}

	lvPayloadElements, sharedKey2AsBytes, edB0PrivateKeyAsBytes, _, err := api.OnE2EEPrekeyUnPack(aepr, preKeyIndex, dataAsHexString)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "INVALID_PREKEY", "NOT_ERROR:UNPACK_ERROR:%v", err.Error())
	}

	if len(lvPayloadElements) < 2 {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:PAYLOAD_LESS_THAN_2_ELEMENTS")
	}

	lvPayloadLoginId := lvPayloadElements[0]
	lvPayloadPassword := lvPayloadElements[1]

	organizationUId := ""
	userLoginId := string(lvPayloadLoginId.Value)
	userPassword := string(lvPayloadPassword.Value)
	if len(lvPayloadElements) > 2 {
		lvPayloadOrganizationUId := lvPayloadElements[2]
		organizationUId = string(lvPayloadOrganizationUId.Value)
	}

	var user utils.JSON
	var userOrganizationMemberships []utils.JSON
	var userLoggedOrganizationId int64
	var userLoggedOrganizationUid string
	var userLoggedOrganization utils.JSON
	var verificationResult bool
	passwordId := passwordIdUnknown
	if s.OnAuthenticateUser != nil {
		verificationResult, user, userLoggedOrganization, err = s.OnAuthenticateUser(aepr, userLoginId, userPassword, organizationUId)
		if err != nil {
			return err
		}
		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, ok := user["id"].(int64)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:USER_ID_NOT_INT64")
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, ok = userLoggedOrganization["id"].(int64)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:ORGANIZATION_ID_NOT_INT64")
		}
		userLoggedOrganizationUid, ok = userLoggedOrganization["uid"].(string)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:ORGANIZATION_UID_NOT_STRING")
		}
	} else {
		_, user, err = user_management.ModuleUserManagement.User.SelectOne(aepr.Context, &aepr.Log, nil, utils.JSON{
			"loginid": userLoginId,
		}, nil, nil)
		if err != nil {
			return err
		}
		if user == nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, ok := user["id"].(int64)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:USER_ID_NOT_INT64")
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, ok = userOrganizationMemberships[0]["organization_id"].(int64)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:ORGANIZATION_ID_NOT_INT64")
		}
		userLoggedOrganizationUid, ok = userOrganizationMemberships[0]["organization_uid"].(string)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:ORGANIZATION_UID_NOT_STRING")
		}

		_, userLoggedOrganization, err = user_management.ModuleUserManagement.Organization.ShouldGetById(aepr.Context, &aepr.Log, userLoggedOrganizationId)
		if err != nil {
			return err
		}

		verificationResult, passwordId, err = verifyPassword(aepr, userId, userPassword)
		if err != nil {
			return err
		}

		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		// Checked after the password so the status is never disclosed without it
		userStatus, _ := utils.GetStringFromKV(user, "status")
		if userStatus != user_management.UserStatusActive {
			return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "USER_SUSPENDED", "NOT_ERROR:USER_IS_NOT_ACTIVE")
		}
	}

	sessionKey, err := GenerateSessionKey()
	if err != nil {
		return err
	}

	userId, ok := user["id"].(int64)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(500, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:USER_ID_NOT_FOUND_IN_USER")
	}
	a := []any{userOrganizationMemberships}
	sessionObject, err := s.makeSession(aepr, userId, sessionKey, user, userLoggedOrganizationId, userLoggedOrganizationUid, userLoggedOrganization, a, false, passwordId)
	if err != nil {
		return err
	}

	// Block login during maintenance mode for users without GLOBAL.SET_MAINTENANCE_MODE privilege
	isMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	if isMaintenance {
		userEffectivePrivilegeIds, ok := sessionObject["user_effective_privilege_ids"].(map[string]int64)
		if ok {
			_, hasMaintenancePrivilege := userEffectivePrivilegeIds[base.PrivilegeNameIdSetMaintenance]
			if !hasMaintenancePrivilege {
				aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
				return nil
			}
		} else {
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
			return nil
		}
	}

	if err = storeMadeSession(aepr, userId, sessionKey, sessionObject, false); err != nil {
		return err
	}

	sessionObjectJSON, err := json.Marshal(sessionObject)
	if err != nil {
		return err
	}

	sessionObjectJSONString := string(sessionObjectJSON)

	lvSessionObject, err := lv.NewLV([]byte(sessionObjectJSONString))
	if err != nil {
		return err
	}

	if api.OnE2EEPrekeyPack == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "NOT_IMPLEMENTED", "NOT_IMPLEMENTED:OnE2EEPrekeyPack_IS_NIL:%v", aepr.EndPoint.EndPointType)
	}

	dataBlockEnvelopeAsHexString, err := api.OnE2EEPrekeyPack(aepr, preKeyIndex, edB0PrivateKeyAsBytes, sharedKey2AsBytes, lvSessionObject)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"d": dataBlockEnvelopeAsHexString,
	})
	return err
}

func (s *DxmSelf) SelfLoginV2(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userLoginId, err := aepr.GetParameterValueAsString("user_login_id")
	if err != nil {
		return err
	}
	_, userPassword, err := aepr.GetParameterValueAsString("user_login_password")
	if err != nil {
		return err
	}
	_, organizationUId, err := aepr.GetParameterValueAsString("organization_uid", "")
	if err != nil {
		return err
	}

	var user utils.JSON
	var userOrganizationMemberships []utils.JSON
	var userLoggedOrganizationId int64
	var userLoggedOrganizationUid string
	var userLoggedOrganization utils.JSON
	var verificationResult bool
	passwordId := passwordIdUnknown
	if s.OnAuthenticateUser != nil {
		verificationResult, user, userLoggedOrganization, err = s.OnAuthenticateUser(aepr, userLoginId, userPassword, organizationUId)
		if err != nil {
			return err
		}
		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userLoggedOrganization, "id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userLoggedOrganization, "uid")
		if err != nil {
			return err
		}
	} else {
		_, user, err = user_management.ModuleUserManagement.User.SelectOne(aepr.Context, &aepr.Log, nil, utils.JSON{
			"loginid": userLoginId,
		}, nil, nil)
		if err != nil {
			return err
		}
		if user == nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userOrganizationMemberships[0], "organization_id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userOrganizationMemberships[0], "organization_uid")
		if err != nil {
			return err
		}

		_, userLoggedOrganization, err = user_management.ModuleUserManagement.Organization.ShouldGetById(aepr.Context, &aepr.Log, userLoggedOrganizationId)
		if err != nil {
			return err
		}

		verificationResult, passwordId, err = verifyPassword(aepr, userId, userPassword)
		if err != nil {
			return err
		}

		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		// Checked after the password so the status is never disclosed without it
		userStatus, _ := utils.GetStringFromKV(user, "status")
		if userStatus != user_management.UserStatusActive {
			return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "USER_SUSPENDED", "NOT_ERROR:USER_IS_NOT_ACTIVE")
		}
	}

	sessionKey, err := GenerateSessionKey()
	if err != nil {
		return err
	}

	userId, ok := user["id"].(int64)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(500, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:USER_ID_NOT_FOUND_IN_USER")
	}
	a := []any{userOrganizationMemberships}
	sessionObject, err := s.makeSession(aepr, userId, sessionKey, user, userLoggedOrganizationId, userLoggedOrganizationUid, userLoggedOrganization, a, false, passwordId)
	if err != nil {
		return err
	}

	// Block login during maintenance mode for users without GLOBAL.SET_MAINTENANCE_MODE privilege
	isMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	if isMaintenance {
		userEffectivePrivilegeIds, ok := sessionObject["user_effective_privilege_ids"].(map[string]int64)
		if ok {
			_, hasMaintenancePrivilege := userEffectivePrivilegeIds[base.PrivilegeNameIdSetMaintenance]
			if !hasMaintenancePrivilege {
				aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
				return nil
			}
		} else {
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
			return nil
		}
	}

	if err = storeMadeSession(aepr, userId, sessionKey, sessionObject, false); err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"session_object": sessionObject,
	})
	return err
}

func (s *DxmSelf) SelfLoginCaptchaV3(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userLoginId, err := aepr.GetParameterValueAsString("user_login_id")
	if err != nil {
		return err
	}
	_, userPassword, err := aepr.GetParameterValueAsString("user_login_password")
	if err != nil {
		return err
	}
	_, organizationUId, err := aepr.GetParameterValueAsString("organization_uid", "")
	if err != nil {
		return err
	}
	_, captchaId, err := aepr.GetParameterValueAsString("captcha_id", "")
	if err != nil {
		return err
	}
	_, captchaText, err := aepr.GetParameterValueAsString("captcha_text", "")
	if err != nil {
		return err
	}

	// Left by the decryption step; an endpoint type whose unpack sets no PRE_KEY_DATA has no captcha to check
	preKeyData, ok := aepr.EncryptionParameters["PRE_KEY_DATA"].(utils.JSON)
	if !ok {
		return errors.Errorf("SelfLoginCaptchaV3:PRE_KEY_DATA_NOT_IN_ENCRYPTION_PARAMETERS:%T", aepr.EncryptionParameters["PRE_KEY_DATA"])
	}

	storedCaptchaId, err := utils.GetStringFromKV(preKeyData, "captcha_id")
	if err != nil {
		return err
	}
	storedCaptchaText, err := utils.GetStringFromKV(preKeyData, "captcha_text")
	if err != nil {
		return err
	}

	if captchaId != storedCaptchaId {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnprocessableEntity, "INVALID_CAPTCHA", "NOT_ERROR:INVALID_CAPTCHA")
		return
	}
	if captchaText != storedCaptchaText {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnprocessableEntity, "INVALID_CAPTCHA", "NOT_ERROR:INVALID_CAPTCHA")
		return
	}

	var user utils.JSON
	var userOrganizationMemberships []utils.JSON
	var userLoggedOrganizationId int64
	var userLoggedOrganizationUid string
	var userLoggedOrganization utils.JSON
	var verificationResult bool
	passwordId := passwordIdUnknown
	if s.OnAuthenticateUser != nil {
		verificationResult, user, userLoggedOrganization, err = s.OnAuthenticateUser(aepr, userLoginId, userPassword, organizationUId)
		if err != nil {
			return err
		}
		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userLoggedOrganization, "id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userLoggedOrganization, "uid")
		if err != nil {
			return err
		}
	} else {
		_, user, err = user_management.ModuleUserManagement.User.SelectOne(aepr.Context, &aepr.Log, nil, utils.JSON{
			"loginid": userLoginId,
		}, nil, nil)
		if err != nil {
			return err
		}
		if user == nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userOrganizationMemberships[0], "organization_id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userOrganizationMemberships[0], "organization_uid")
		if err != nil {
			return err
		}

		_, userLoggedOrganization, err = user_management.ModuleUserManagement.Organization.ShouldGetById(aepr.Context, &aepr.Log, userLoggedOrganizationId)
		if err != nil {
			return err
		}

		verificationResult, passwordId, err = verifyPassword(aepr, userId, userPassword)
		if err != nil {
			return err
		}

		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		// Checked after the password so the status is never disclosed without it
		userStatus, _ := utils.GetStringFromKV(user, "status")
		if userStatus != user_management.UserStatusActive {
			return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "USER_SUSPENDED", "NOT_ERROR:USER_IS_NOT_ACTIVE")
		}
	}

	sessionKey, err := GenerateSessionKey()
	if err != nil {
		return err
	}

	userId, ok := user["id"].(int64)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(500, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:USER_ID_NOT_FOUND_IN_USER")
	}
	a := []any{userOrganizationMemberships}
	sessionObject, err := s.makeSession(aepr, userId, sessionKey, user, userLoggedOrganizationId, userLoggedOrganizationUid, userLoggedOrganization, a, false, passwordId)
	if err != nil {
		return err
	}

	// Block login during maintenance mode for users without GLOBAL.SET_MAINTENANCE_MODE privilege
	isMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	if isMaintenance {
		userEffectivePrivilegeIds, ok := sessionObject["user_effective_privilege_ids"].(map[string]int64)
		if ok {
			_, hasMaintenancePrivilege := userEffectivePrivilegeIds[base.PrivilegeNameIdSetMaintenance]
			if !hasMaintenancePrivilege {
				aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
				return nil
			}
		} else {
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
			return nil
		}
	}

	if err = storeMadeSession(aepr, userId, sessionKey, sessionObject, false); err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"session_object": sessionObject,
	})
	return err
}

// RegenerateSessionObject makes the session of the user with the user's rights of now. allowed is false when the rights do
// not allow the endpoint of the request; the session then lacks the fields of OnCreateSessionObject. An error means that
// there is no session to use, also when OnCreateSessionObject returned no session and no error. A role that is marked as
// deleted gives no right and is not in user_role_memberships.
//
// It does not read user and userLoggedOrganization again. A caller that read them before a change of the user's rights
// makes a session that looks current and holds the old rows: read ReadOrInitUserPrivilegeVersion first, then the rows,
// and put that version in privilege_version of the session. The same goes for user_password_id of a session that is made
// again: keep the value of the old session, or a session with an earlier password goes on.
func (s *DxmSelf) RegenerateSessionObject(aepr *api.DXAPIEndPointRequest, userId int64, sessionKey string, user utils.JSON, userLoggedOrganizationId int64,
	userLoggedOrganizationUid string, userLoggedOrganization utils.JSON, userOrganizationMemberships []any) (sessionObject utils.JSON, allowed bool, err error) {
	var userEffectivePrivilegeIds map[string]int64

	// Read before the rights: when they change in between, the session holds the version before the change and the next
	// request refreshes it. Read after them, it would hold the old rights at the new version and look current.
	privilegeVersion, err := user_management.ModuleUserManagement.ReadOrInitUserPrivilegeVersion(aepr.Context, userId)
	if err != nil {
		return nil, false, err
	}

	passwordId, err := user_management.ModuleUserManagement.UserPasswordId(aepr.Context, &aepr.Log, userId)
	if err != nil {
		return nil, false, err
	}

	_, userRoleMemberships, err := user_management.ModuleUserManagement.UserRoleMembership.Select(aepr.Context, &aepr.Log, nil, utils.JSON{
		"user_id": userId,
	}, nil, db.DXDatabaseTableFieldsOrderBy{"id": "ASC"}, nil, nil)
	if err != nil {
		return nil, false, err
	}

	// The soft delete of a role leaves its memberships and its privileges as they are, so the role itself is asked too.
	heldRoleMemberships := userRoleMemberships[:0]
	for _, roleMembership := range userRoleMemberships {
		_, role, err := user_management.ModuleUserManagement.Role.SelectOne(aepr.Context, &aepr.Log, []string{"id"}, utils.JSON{
			"id": roleMembership["role_id"],
		}, nil, nil)
		if err != nil {
			return nil, false, err
		}
		if role != nil {
			heldRoleMemberships = append(heldRoleMemberships, roleMembership)
		}
	}
	userRoleMemberships = heldRoleMemberships

	userEffectivePrivilegeIds = map[string]int64{}
	for _, roleMembership := range userRoleMemberships {
		_, rolePrivileges, err := user_management.ModuleUserManagement.RolePrivilege.Select(aepr.Context, &aepr.Log, nil, utils.JSON{
			"role_id": roleMembership["role_id"],
		}, nil, nil, nil, nil)
		if err != nil {
			return nil, false, err
		}
		for _, v1 := range rolePrivileges {
			privilegeNameId, err := utils.GetStringFromKV(v1, "privilege_nameid")
			if err != nil {
				return nil, false, err
			}

			privilegeId, err := utils.GetInt64FromKV(v1, "privilege_id")
			if err != nil {
				return nil, false, err
			}
			if privilegeNameId == "EVERYTHING" {
				// Preserve the EVERYTHING marker in the effective-privilege map so
				// privilege-based bypass checks (CallerHasEverythingPrivilege) can
				// detect full-access roles. The inner expansion still feeds every
				// concrete privilege into the map for endpoint-level authorization.
				if _, exists := userEffectivePrivilegeIds["EVERYTHING"]; !exists {
					userEffectivePrivilegeIds["EVERYTHING"] = privilegeId
				}
				_, rolePrivileges, err := user_management.ModuleUserManagement.Privilege.Select(aepr.Context, &aepr.Log, nil, nil, nil, nil, nil, nil)
				if err != nil {
					return nil, false, err
				}
				for _, v2 := range rolePrivileges {
					privilegeNameId, err := utils.GetStringFromKV(v2, "nameid")
					if err != nil {
						return nil, false, err
					}
					privilegeId, err := utils.GetInt64FromKV(v2, "id")
					if err != nil {
						return nil, false, err
					}
					if privilegeNameId != "EVERYTHING" {
						_, exists := userEffectivePrivilegeIds[privilegeNameId]
						if !exists {
							userEffectivePrivilegeIds[privilegeNameId] = privilegeId
						}
					}

				}
			} else {
				_, exists := userEffectivePrivilegeIds[privilegeNameId]
				if !exists {
					userEffectivePrivilegeIds[privilegeNameId] = privilegeId
				}
			}
		}
	}

	menuTreeRoot, err := s.fetchMenuTree(aepr.Context, &aepr.Log, userEffectivePrivilegeIds)
	if err != nil {
		return nil, false, err
	}

	// Extract user language preference (default to 'id' if not set)
	userLanguage, languageErr := utils.GetStringFromKV(user, "language")
	if languageErr != nil || userLanguage == "" {
		userLanguage = "id" // Default to Indonesian
	}

	sessionObject = utils.JSON{
		"session_key":                   sessionKey,
		"user_id":                       userId,
		"user":                          user,
		"language":                      userLanguage,
		"organization_id":               userLoggedOrganizationId,
		"organization_uid":              userLoggedOrganizationUid,
		"organization":                  userLoggedOrganization,
		"user_organization_memberships": userOrganizationMemberships,
		"user_role_memberships":         userRoleMemberships,
		"user_effective_privilege_ids":  userEffectivePrivilegeIds,
		"menu_tree_root":                menuTreeRoot,
		"privilege_version":             privilegeVersion,
		sessionPasswordId:               passwordId,
	}

	if len(aepr.EndPoint.Privileges) > 0 {
		allowed = false
		for k := range userEffectivePrivilegeIds {
			if slices.Contains(aepr.EndPoint.Privileges, k) {
				allowed = true
			}
		}
	} else {
		allowed = true
	}
	if !allowed {
		return sessionObject, false, nil
	}

	if s.OnCreateSessionObject != nil {
		sessionObject, err = s.OnCreateSessionObject(aepr, user, userLoggedOrganization, sessionObject)
		if err != nil {
			return sessionObject, true, err
		}
		if sessionObject == nil {
			return nil, true, errors.New("it returned no session object and no error")
		}
	}

	return sessionObject, true, nil
}

func GenerateSessionKey() (string, error) {
	a, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	b, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}

	c, err := uuid.NewV7()
	if err != nil {
		return "", err
	}
	d, err := uuid.NewRandom()
	if err != nil {
		return "", err
	}

	z := a.String() + b.String() + c.String() + d.String()

	sessionKey := strings.ReplaceAll(z, "-", "")
	return sessionKey, nil
}

func (s *DxmSelf) SelfLoginCaptcha(aepr *api.DXAPIEndPointRequest) (err error) {

	_, preKeyIndex, err := aepr.GetParameterValueAsString("i")
	if err != nil {
		return err
	}
	_, dataAsHexString, err := aepr.GetParameterValueAsString("d")
	if err != nil {
		return err
	}

	if api.OnE2EEPrekeyUnPack == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "NOT_IMPLEMENTED", "NOT_IMPLEMENTED:OnE2EEPrekeyUnPack_IS_NIL:%v", aepr.EndPoint.EndPointType)
	}

	lvPayloadElements, sharedKey2AsBytes, edB0PrivateKeyAsBytes, preKeyData, err := api.OnE2EEPrekeyUnPack(aepr, preKeyIndex, dataAsHexString)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "REFRESH_CAPTCHA", "NOT_ERROR:UNPACK_ERROR:%v", err.Error())
	}

	if preKeyData == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "REFRESH_CAPTCHA", "NOT_ERROR:UNPACK_ERROR:PREKEY_NOT_FOUND")
	}

	storedCaptchaId, err := utils.GetStringFromKV(preKeyData, "captcha_id")
	if err != nil {
		return err
	}
	storedCaptchaText, err := utils.GetStringFromKV(preKeyData, "captcha_text")
	if err != nil {
		return err
	}

	if len(lvPayloadElements) < 5 {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:PAYLOAD_LESS_THAN_5_ELEMENTS")
	}

	lvPayloadLoginId := lvPayloadElements[0]
	lvPayloadPassword := lvPayloadElements[1]
	lvPayloadOrganizationUId := lvPayloadElements[2]
	lvPayloadCaptchaId := lvPayloadElements[3]
	lvPayloadCaptchaText := lvPayloadElements[4]

	userLoginId := string(lvPayloadLoginId.Value)
	userPassword := string(lvPayloadPassword.Value)
	organizationUId := string(lvPayloadOrganizationUId.Value)
	captchaId := string(lvPayloadCaptchaId.Value)
	captchaText := string(lvPayloadCaptchaText.Value)

	if captchaId != storedCaptchaId {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnprocessableEntity, "INVALID_CAPTCHA", "NOT_ERROR:INVALID_CAPTCHA")
		return
	}
	if captchaText != storedCaptchaText {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnprocessableEntity, "INVALID_CAPTCHA", "NOT_ERROR:INVALID_CAPTCHA")
		return
	}

	var user utils.JSON
	var userOrganizationMemberships []utils.JSON
	var userLoggedOrganizationId int64
	var userLoggedOrganizationUid string
	var userLoggedOrganization utils.JSON
	var verificationResult bool
	passwordId := passwordIdUnknown
	if s.OnAuthenticateUser != nil {
		verificationResult, user, userLoggedOrganization, err = s.OnAuthenticateUser(aepr, userLoginId, userPassword, organizationUId)
		if err != nil {
			return err
		}
		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userLoggedOrganization, "id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userLoggedOrganization, "uid")
		if err != nil {
			return err
		}
	} else {
		_, user, err = user_management.ModuleUserManagement.User.SelectOne(aepr.Context, &aepr.Log, nil, utils.JSON{
			"loginid": userLoginId,
		}, nil, nil)
		if err != nil {
			return err
		}
		if user == nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userOrganizationMemberships[0], "organization_id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userOrganizationMemberships[0], "organization_uid")
		if err != nil {
			return err
		}

		_, userLoggedOrganization, err = user_management.ModuleUserManagement.Organization.ShouldGetById(aepr.Context, &aepr.Log, userLoggedOrganizationId)
		if err != nil {
			return err
		}

		verificationResult, passwordId, err = verifyPassword(aepr, userId, userPassword)
		if err != nil {
			return err
		}

		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		// Checked after the password so the status is never disclosed without it
		userStatus, _ := utils.GetStringFromKV(user, "status")
		if userStatus != user_management.UserStatusActive {
			return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "USER_SUSPENDED", "NOT_ERROR:USER_IS_NOT_ACTIVE")
		}
	}

	sessionKey, err := GenerateSessionKey()
	if err != nil {
		return err
	}

	userId, err := utils.GetInt64FromKV(user, "id")
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(500, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:USER_ID_NOT_FOUND_IN_USER")
	}
	a := []any{userOrganizationMemberships}
	sessionObject, err := s.makeSession(aepr, userId, sessionKey, user, userLoggedOrganizationId, userLoggedOrganizationUid, userLoggedOrganization, a, false, passwordId)
	if err != nil {
		return err
	}

	// Block login during maintenance mode for users without GLOBAL.SET_MAINTENANCE_MODE privilege
	isMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	if isMaintenance {
		userEffectivePrivilegeIds, ok := sessionObject["user_effective_privilege_ids"].(map[string]int64)
		if ok {
			_, hasMaintenancePrivilege := userEffectivePrivilegeIds[base.PrivilegeNameIdSetMaintenance]
			if !hasMaintenancePrivilege {
				aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
				return nil
			}
		} else {
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
			return nil
		}
	}

	if err = storeMadeSession(aepr, userId, sessionKey, sessionObject, false); err != nil {
		return err
	}

	sessionObjectJSON, err := json.Marshal(sessionObject)
	if err != nil {
		return err
	}

	sessionObjectJSONString := string(sessionObjectJSON)

	lvSessionObject, err := lv.NewLV([]byte(sessionObjectJSONString))
	if err != nil {
		return err
	}

	if api.OnE2EEPrekeyPack == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "NOT_IMPLEMENTED", "NOT_IMPLEMENTED:OnE2EEPrekeyPack_IS_NIL:%v", aepr.EndPoint.EndPointType)
	}

	dataBlockEnvelopeAsHexString, err := api.OnE2EEPrekeyPack(aepr, preKeyIndex, edB0PrivateKeyAsBytes, sharedKey2AsBytes, lvSessionObject)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"d": dataBlockEnvelopeAsHexString,
	})
	return err
}

func (s *DxmSelf) SelfLoginCaptchaV2(aepr *api.DXAPIEndPointRequest) (err error) {

	_, preKeyIndex, err := aepr.GetParameterValueAsString("i")
	if err != nil {
		return err
	}
	_, dataAsHexString, err := aepr.GetParameterValueAsString("d")
	if err != nil {
		return err
	}

	if api.OnE2EEPrekeyUnPack == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "NOT_IMPLEMENTED", "NOT_IMPLEMENTED:OnE2EEPrekeyUnPack_IS_NIL:%v", aepr.EndPoint.EndPointType)
	}

	lvPayloadElements, sharedKey2AsBytes, edB0PrivateKeyAsBytes, preKeyData, err := api.OnE2EEPrekeyUnPack(aepr, preKeyIndex, dataAsHexString)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "INVALID_PREKEY", "NOT_ERROR:UNPACK_ERROR:%v", err.Error())
	}

	if len(lvPayloadElements) < 2 {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:PAYLOAD_LESS_THAN_2_ELEMENTS")
	}

	lvPayloadHeader := lvPayloadElements[0]
	lvPayloadBody := lvPayloadElements[1]

	payLoadHeaderAsBase64 := lvPayloadHeader.Value
	payLoadHeaderAsBytes, err := base64.StdEncoding.DecodeString(string(payLoadHeaderAsBase64))
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_DECODED_PAYLOAD_HEADER_FROM_BASE64")
	}
	payloadHeader := map[string]string{}
	err = json.Unmarshal(payLoadHeaderAsBytes, &payloadHeader)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_UNMARSHAL_PAYLOAD_HEADER_BYTES")
	}

	aepr.EncryptionParameters = utils.JSON{
		"PRE_KEY_INDEX":              preKeyIndex,
		"SHARED_KEY_2_AS_BYTES":      sharedKey2AsBytes,
		"ED_B0_PRIVATE_KEY_AS_BYTES": edB0PrivateKeyAsBytes,
		"PRE_KEY_DATA":               preKeyData,
	}
	aepr.EffectiveRequestHeader = payloadHeader

	payLoadBodyAsBase64 := lvPayloadBody.Value
	payLoadBodyAsBytes, err := base64.StdEncoding.DecodeString(string(payLoadBodyAsBase64))
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_DECODED_PAYLOAD_BODY_FROM_BASE64")
	}
	payloadBodyAsJSON := utils.JSON{}
	err = json.Unmarshal(payLoadBodyAsBytes, &payloadBodyAsJSON)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_UNMARSHAL_PAYLOAD_BODY_BYTES")
	}

	userLoginId, err := utils.GetStringFromKV(payloadBodyAsJSON, "user_login_id")
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_UNMARSHAL_PAYLOAD_BODY_BYTES")
	}
	userPassword, err := utils.GetStringFromKV(payloadBodyAsJSON, "user_login_password")
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_UNMARSHAL_PAYLOAD_BODY_BYTES")
	}
	organizationUId, err := utils.GetStringFromKV(payloadBodyAsJSON, "organization_uid")
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_UNMARSHAL_PAYLOAD_BODY_BYTES")
	}
	captchaId, err := utils.GetStringFromKV(payloadBodyAsJSON, "captcha_id")
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_UNMARSHAL_PAYLOAD_BODY_BYTES")
	}
	captchaText, err := utils.GetStringFromKV(payloadBodyAsJSON, "captcha_text")
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:INVALID_UNMARSHAL_PAYLOAD_BODY_BYTES")
	}

	if preKeyData == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "INVALID_PREKEY", "NOT_ERROR:UNPACK_ERROR:PREKEY_NOT_FOUND")
	}

	storedCaptchaId, err := utils.GetStringFromKV(preKeyData, "captcha_id")
	if err != nil {
		return err
	}
	storedCaptchaText, err := utils.GetStringFromKV(preKeyData, "captcha_text")
	if err != nil {
		return err
	}

	if captchaId != storedCaptchaId {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnprocessableEntity, "INVALID_CAPTCHA", "NOT_ERROR:INVALID_CAPTCHA")
		return
	}
	if captchaText != storedCaptchaText {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnprocessableEntity, "INVALID_CAPTCHA", "NOT_ERROR:INVALID_CAPTCHA")
		return
	}

	var user utils.JSON
	var userOrganizationMemberships []utils.JSON
	var userLoggedOrganizationId int64
	var userLoggedOrganizationUid string
	var userLoggedOrganization utils.JSON
	var verificationResult bool
	passwordId := passwordIdUnknown
	if s.OnAuthenticateUser != nil {
		verificationResult, user, userLoggedOrganization, err = s.OnAuthenticateUser(aepr, userLoginId, userPassword, organizationUId)
		if err != nil {
			return err
		}
		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userLoggedOrganization, "id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userLoggedOrganization, "uid")
		if err != nil {
			return err
		}
	} else {
		_, user, err = user_management.ModuleUserManagement.User.SelectOne(aepr.Context, &aepr.Log, nil, utils.JSON{
			"loginid": userLoginId,
		}, nil, nil)
		if err != nil {
			return err
		}
		if user == nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userId, err := utils.GetInt64FromKV(user, "id")
		if err != nil {
			return err
		}

		us := utils.JSON{
			"user_id": userId,
		}

		if organizationUId != "" {
			us["organization_uid"] = organizationUId
		}

		_, userOrganizationMemberships, err = user_management.ModuleUserManagement.UserOrganizationMembership.Select(aepr.Context, &aepr.Log, nil, us, nil,
			db.DXDatabaseTableFieldsOrderBy{"order_index": "asc"}, nil, nil)
		if err != nil {
			return err
		}

		if len(userOrganizationMemberships) == 0 {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		userLoggedOrganizationId, err = utils.GetInt64FromKV(userOrganizationMemberships[0], "organization_id")
		if err != nil {
			return err
		}
		userLoggedOrganizationUid, err = utils.GetStringFromKV(userOrganizationMemberships[0], "organization_uid")
		if err != nil {
			return err
		}

		_, userLoggedOrganization, err = user_management.ModuleUserManagement.Organization.ShouldGetById(aepr.Context, &aepr.Log, userLoggedOrganizationId)
		if err != nil {
			return err
		}

		verificationResult, passwordId, err = verifyPassword(aepr, userId, userPassword)
		if err != nil {
			return err
		}

		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		// Checked after the password so the status is never disclosed without it
		userStatus, _ := utils.GetStringFromKV(user, "status")
		if userStatus != user_management.UserStatusActive {
			return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "USER_SUSPENDED", "NOT_ERROR:USER_IS_NOT_ACTIVE")
		}
	}

	sessionKey, err := GenerateSessionKey()
	if err != nil {
		return err
	}

	userId, ok := user["id"].(int64)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(500, "INTERNAL_ERROR", "SHOULD_NOT_HAPPEN:USER_ID_NOT_FOUND_IN_USER")
	}
	a := []any{userOrganizationMemberships}
	sessionObject, err := s.makeSession(aepr, userId, sessionKey, user, userLoggedOrganizationId, userLoggedOrganizationUid, userLoggedOrganization, a, false, passwordId)
	if err != nil {
		return err
	}

	// Block login during maintenance mode for users without GLOBAL.SET_MAINTENANCE_MODE privilege
	isMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	if isMaintenance {
		userEffectivePrivilegeIds, ok := sessionObject["user_effective_privilege_ids"].(map[string]int64)
		if ok {
			_, hasMaintenancePrivilege := userEffectivePrivilegeIds[base.PrivilegeNameIdSetMaintenance]
			if !hasMaintenancePrivilege {
				aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
				return nil
			}
		} else {
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
			return nil
		}
	}

	if err = storeMadeSession(aepr, userId, sessionKey, sessionObject, false); err != nil {
		return err
	}

	sessionObjectJSON, err := json.Marshal(sessionObject)
	if err != nil {
		return err
	}

	sessionObjectJSONString := string(sessionObjectJSON)

	lvSessionObject, err := lv.NewLV([]byte(sessionObjectJSONString))
	if err != nil {
		return err
	}

	if api.OnE2EEPrekeyPack == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "NOT_IMPLEMENTED", "NOT_IMPLEMENTED:OnE2EEPrekeyPack_IS_NIL:%v", aepr.EndPoint.EndPointType)
	}

	dataBlockEnvelopeAsHexString, err := api.OnE2EEPrekeyPack(aepr, preKeyIndex, edB0PrivateKeyAsBytes, sharedKey2AsBytes, lvSessionObject)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"d": dataBlockEnvelopeAsHexString,
	})

	return err
}

func (s *DxmSelf) SelfLoginToken(aepr *api.DXAPIEndPointRequest) (err error) {
	sessionObject, ok := aepr.LocalData["session_object"].(utils.JSON)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_KEY_EXPIRED", "NOT_ERROR:NO_SESSION_OBJECT")
	}
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	sessionKey, err := utils.GetStringFromKV(sessionObject, "session_key")
	if err != nil {
		return err
	}
	userLoggedOrganizationId, err := utils.GetInt64FromKV(aepr.LocalData, "organization_id")
	if err != nil {
		return err
	}
	userLoggedOrganizationUid, err := utils.GetStringFromKV(aepr.LocalData, "organization_uid")
	if err != nil {
		return err
	}
	userLoggedOrganization, err := utils.GetVFromKV[utils.JSON](aepr.LocalData, "organization")
	if err != nil {
		return err
	}
	userOrganizationMemberships, err := utils.GetVFromKV[[]interface{}](aepr.LocalData, "user_organization_memberships")
	if err != nil {
		return err
	}

	sessionObject, err = s.makeSession(aepr, userId, sessionKey, nil, userLoggedOrganizationId, userLoggedOrganizationUid, userLoggedOrganization, userOrganizationMemberships, true, passwordIdOfSession(sessionObject))
	if err != nil {
		return err
	}

	// Block login during maintenance mode for users without GLOBAL.SET_MAINTENANCE_MODE privilege
	isMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	if isMaintenance {
		userEffectivePrivilegeIds, ok := sessionObject["user_effective_privilege_ids"].(map[string]int64)
		if ok {
			_, hasMaintenancePrivilege := userEffectivePrivilegeIds[base.PrivilegeNameIdSetMaintenance]
			if !hasMaintenancePrivilege {
				aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
				return nil
			}
		} else {
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
			return nil
		}
	}

	if err = storeMadeSession(aepr, userId, sessionKey, sessionObject, true); err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"session_object": sessionObject,
	})
	return err
}

// SessionKeyToSessionObject reads the session of sessionKey from the session store, renews its lifetime and puts its
// user and organization in aepr. When the store does not answer (503 SESSION_REFRESH_FAILED) or the session configuration
// is missing (500 SESSION_CONFIGURATION_INVALID), the error holds an api.DXAPIError: the session may still be good. Any
// other error means that the key has no usable session. No error holds the session key.
func SessionKeyToSessionObject(aepr *api.DXAPIEndPointRequest, sessionKey string) (sessionObject utils.JSON, err error) {
	// The read below sets the lifetime of the key. A privilege version must keep having none.
	if user_management.IsPrivilegeVersionKey(sessionKey) {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_NOT_FOUND", "NOT_ERROR:SESSION_NOT_FOUND")
	}
	sessionKeyTTLAsDuration, err := sessionTTL()
	if err != nil {
		return nil, err
	}

	sessionObject, err = readStoredSession(aepr.Context, sessionKey, sessionKeyTTLAsDuration)
	if err != nil {
		var syntaxErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &syntaxErr) || errors.As(err, &typeErr) {
			// The store answered, but no later request can decode this value either: only a new sign-in helps.
			return nil, err
		}
		return nil, newSessionServerFault("SESSION_REFRESH_FAILED",
			"reading the session of the request",
			"the server could not read the session from its session store",
			"send the request again in a moment and keep the session key, the server did not end the session; "+nextWhenItKeepsFailing,
			sessionStoreStep("GetEx"), err)
	}
	if sessionObject == nil {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_NOT_FOUND", "NOT_ERROR:SESSION_NOT_FOUND")
	}
	userId, err := utilsJSON.GetInt64(sessionObject, "user_id")
	if err != nil {
		return nil, err
	}
	user, err := utils.GetVFromKV[utils.JSON](sessionObject, "user")
	if err != nil {
		return nil, err
	}
	userUid, err := utilsJSON.GetString(user, "uid")
	if err != nil {
		return nil, err
	}
	userLoginId, err := utilsJSON.GetString(user, "loginid")
	if err != nil {
		return nil, err
	}
	userFullName, err := utilsJSON.GetString(user, "fullname")
	if err != nil {
		return nil, err
	}
	organization, err := utils.GetVFromKV[utils.JSON](sessionObject, "organization")
	if err != nil {
		return nil, err
	}
	organizationId, err := utilsJSON.GetInt64(organization, "id")
	if err != nil {
		return nil, err
	}
	organizationUid, err := utilsJSON.GetString(organization, "uid")
	if err != nil {
		return nil, err
	}
	organizationName, err := utilsJSON.GetString(organization, "name")
	if err != nil {
		return nil, err
	}
	userOrganizationMemberships, ok := sessionObject["user_organization_memberships"].([]interface{})
	if !ok {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "", "NOT_ERROR:USER_ORGANIZATION_MEMBERSHIPS_NOT_FOUND")
	}

	if user == nil {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "", "USER_NOT_FOUND")
	}

	// Extract user language from session (default to 'id' if not set)
	userLanguage, err := utilsJSON.GetString(sessionObject, "language")
	if err != nil || userLanguage == "" {
		userLanguage = "id" // Default to Indonesian
	}

	aepr.LocalData["session_object"] = sessionObject
	aepr.LocalData["session_key"] = sessionKey
	aepr.LocalData["user_id"] = userId
	aepr.LocalData["user_uid"] = userUid
	aepr.LocalData["user"] = user
	aepr.LocalData["language"] = userLanguage
	aepr.LocalData["organization_id"] = organizationId
	aepr.LocalData["organization_uid"] = organizationUid
	aepr.LocalData["organization_name"] = organizationName
	aepr.LocalData["organization"] = organization
	aepr.LocalData["user_organization_memberships"] = userOrganizationMemberships

	aepr.CurrentUser.Id = utils.Int64ToString(userId)
	aepr.CurrentUser.Uid = userUid
	aepr.CurrentUser.LoginId = userLoginId
	aepr.CurrentUser.FullName = userFullName
	aepr.CurrentUser.OrganizationId = utils.Int64ToString(organizationId)
	aepr.CurrentUser.OrganizationUid = organizationUid
	aepr.CurrentUser.OrganizationName = organizationName

	return sessionObject, nil
}

func CheckUserPrivilegeForEndPoint(aepr *api.DXAPIEndPointRequest, userEffectivePrivilegeIds utils.JSON) (err error) {
	if aepr.EndPoint.Privileges == nil {
		return nil
	}
	if len(aepr.EndPoint.Privileges) == 0 {
		return nil
	}

	for k := range userEffectivePrivilegeIds {
		if slices.Contains(aepr.EndPoint.Privileges, k) {
			return nil
		}
	}

	return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "", "NOT_ERROR:USER_ROLE_PRIVILEGE_FORBIDDEN")
}

// CheckMaintenanceMode refuses the request during maintenance, unless the user has the privilege to set the mode, and
// then checks the privileges of the endpoint. When the global store does not answer, see RefuseWhenSystemModeUnknown.
func (s *DxmSelf) CheckMaintenanceMode(aepr *api.DXAPIEndPointRequest, userEffectivePrivilegeIds utils.JSON) (err error) {
	isMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	if !isMaintenance {
		return CheckUserPrivilegeForEndPoint(aepr, userEffectivePrivilegeIds)
	}
	// The system now in maintenance mode
	_, ok := userEffectivePrivilegeIds[base.PrivilegeNameIdSetMaintenance]
	if !ok {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusServiceUnavailable, "SYSTEM_UNDER_MAINTENANCE", ErrorSystemUnderMaintenance)
		// If the user has no PrivilegeNameIdSetMaintenance then false
		return nil
	}
	return CheckUserPrivilegeForEndPoint(aepr, userEffectivePrivilegeIds)
}

// What the client is told when a session refresh fails: the version of the rights could not be read, the rights changed
// and the new ones could not be loaded, a reload that the client asked for (SelfLoginToken) failed, or the user's row does
// not say whether the password must change.
const (
	refreshCauseVersionUnknown = "the server could not check whether the rights changed"
	refreshCauseReloadFailed   = "the rights changed and the server could not load the new ones"
	refreshCauseSessionNotMade = "the server could not make the session with the user's current rights"
	refreshCausePasswordMark   = "the server could not check whether the user must change the password"
	refreshCauseLanguage       = "the language is saved, but the server could not put it in the session"
)

const nextWhenItKeepsFailing = "if it keeps failing, send the error_log_ref to the service's operator, who can find the full error in the log"

// newSessionServerFault is the error of a session that the server could not read, make or reload: 503 with the reason
// code. The client is answered from the api.DXAPIError inside, which holds operation, clientCause and next; detail (the
// call that failed) and cause go to the log only, with the whole chain.
func newSessionServerFault(code string, operation string, clientCause string, next string, detail string, cause error) error {
	answer := api.NewAPIError(http.StatusServiceUnavailable, code, operation, errors.New(clientCause), next)
	return fmt.Errorf("%w: %s: %w", answer, detail, cause)
}

// sessionTTL is the lifetime of a session, system.sessions.session_ttl_in_seconds. Its error holds an api.DXAPIError: a
// service without the setting can neither make nor read a session, and no request of a client changes that.
func sessionTTL() (time.Duration, error) {
	cause := "the configuration system is not loaded"
	if system, ok := configuration.Manager.Configurations["system"]; ok && system != nil && system.Data != nil {
		cause = ErrorConfigSystemSessionsNotFound
		if sessions, ok := (*system.Data)["sessions"].(utils.JSON); ok {
			if seconds, ok := sessions["session_ttl_in_seconds"].(int); ok {
				return time.Duration(seconds) * time.Second, nil
			}
			cause = fmt.Sprintf("SHOULD_NOT_HAPPEN:SESSIONS_TTL_SECOND_NOT_FOUND_OR_NOT_INT: it has the type %T", sessions["session_ttl_in_seconds"])
		}
	}
	answer := api.NewAPIError(http.StatusInternalServerError, "SESSION_CONFIGURATION_INVALID",
		"reading the settings of the sessions",
		errors.New("a setting of the server is missing or wrong"),
		"send the error_log_ref to the service's operator, who can find the setting in the log; the server did not end any session")
	return 0, fmt.Errorf("%w: system.sessions.session_ttl_in_seconds must be a whole number of seconds: %s", answer, cause)
}

// The session store names the key in its errors, and the key of a session is the user's credential: these functions keep
// it out of the errors they return, which go to the log and into answers.

func readStoredSession(ctx context.Context, sessionKey string, ttl time.Duration) (utils.JSON, error) {
	sessionObject, err := user_management.ModuleUserManagement.SessionRedis.GetEx(ctx, sessionKey, ttl)
	return sessionObject, withoutSessionKey(err, sessionKey)
}

func storeSession(ctx context.Context, sessionKey string, sessionObject utils.JSON, ttl time.Duration) error {
	return withoutSessionKey(user_management.ModuleUserManagement.SessionRedis.Set(ctx, sessionKey, sessionObject, ttl), sessionKey)
}

// replaceStoredSession stores the session only when its key is still in the store. isStored is false for a session that
// ended meanwhile, for example with a sign-out: storing it would let it live again.
func replaceStoredSession(ctx context.Context, sessionKey string, sessionObject utils.JSON, ttl time.Duration) (isStored bool, err error) {
	value, err := json.Marshal(sessionObject)
	if err != nil {
		return false, withoutSessionKey(err, sessionKey)
	}
	store := user_management.ModuleUserManagement.SessionRedis
	if store.Connection == nil {
		return false, errors.Errorf("REDIS_NOT_CONNECTED:%s", store.NameId)
	}
	isStored, err = store.Connection.SetXX(ctx, sessionKey, value, ttl).Result()
	return isStored, withoutSessionKey(err, sessionKey)
}

// endStoredSession deletes a session whose user has no access any more. When that fails, the session is refused again at
// its next request, so the failure goes to the log only.
func endStoredSession(aepr *api.DXAPIEndPointRequest, userId int64, sessionKey string) {
	if err := deleteStoredSession(aepr.Context, sessionKey); err != nil {
		aepr.Log.Warnf("SESSION_NOT_DELETED: the session of user %d, who has no access any more, is still in the session store; "+
			"each request with it is refused: %v", userId, err)
	}
}

func deleteStoredSession(ctx context.Context, sessionKey string) error {
	return withoutSessionKey(user_management.ModuleUserManagement.SessionRedis.Delete(ctx, sessionKey), sessionKey)
}

// withoutSessionKey is the outermost error in err's chain whose text does not hold sessionKey, or the innermost one with
// the key replaced.
func withoutSessionKey(err error, sessionKey string) error {
	for err != nil && sessionKey != "" && strings.Contains(err.Error(), sessionKey) {
		inner := errors.Unwrap(err)
		if inner == nil {
			return errors.New(strings.ReplaceAll(err.Error(), sessionKey, "(session key)"))
		}
		err = inner
	}
	return err
}

// sessionStoreStep names, for the log, a call to the session store that failed.
func sessionStoreStep(call string) string {
	return "SessionRedis." + call + " on Redis " + user_management.ModuleUserManagement.SessionRedis.NameId
}

// endedAccess is the answer to a user who may have no session any more.
type endedAccess struct {
	status int
	reason string
	detail string
}

// currentUserAndOrganization reads the rows of the user and, with an organizationId above 0, of the organization. ended is
// set when they allow no session. A caller reads the privilege version before it: a change of the rows after this read
// then raises the version above the one the session holds. step is the read that failed with err.
func currentUserAndOrganization(aepr *api.DXAPIEndPointRequest, userId int64, organizationId int64) (user utils.JSON, organization utils.JSON, ended *endedAccess, step string, err error) {
	_, user, err = user_management.ModuleUserManagement.User.GetById(aepr.Context, &aepr.Log, userId)
	if err != nil {
		return nil, nil, nil, "User.GetById", err
	}
	if user == nil {
		return nil, nil, &endedAccess{http.StatusUnauthorized, "SESSION_EXPIRED", "NOT_ERROR:USER_NOT_FOUND_ON_PRIVILEGE_REFRESH"}, "", nil
	}
	userStatus, _ := utils.GetStringFromKV(user, "status")
	if userStatus != user_management.UserStatusActive {
		return nil, nil, &endedAccess{http.StatusForbidden, "USER_SUSPENDED", "USER_IS_NOT_ACTIVE"}, "", nil
	}
	if organizationId <= 0 {
		return user, nil, nil, "", nil
	}
	_, organization, err = user_management.ModuleUserManagement.Organization.GetById(aepr.Context, &aepr.Log, organizationId)
	if err != nil {
		return nil, nil, nil, fmt.Sprintf("Organization.GetById(%d)", organizationId), err
	}
	if organization == nil {
		return nil, nil, &endedAccess{http.StatusForbidden, "ORGANIZATION_NOT_FOUND", "ORGANIZATION_NOT_FOUND_ON_PRIVILEGE_REFRESH"}, "", nil
	}
	isDeleted, _ := organization["is_deleted"].(bool)
	organizationStatus, _ := utils.GetStringFromKV(organization, "status")
	if isDeleted || organizationStatus == user_management.OrganizationStatusDeleted {
		return nil, nil, &endedAccess{http.StatusForbidden, "ORGANIZATION_DELETED", "ORGANIZATION_IS_DELETED"}, "", nil
	}
	return user, organization, nil, "", nil
}

// makeSession makes the session of a user who signs in, or, with signedIn, of a user who has one and asks for a new one.
// It answers the request itself when it returns an error.
//
// The privilege version is read first, then the user and the organization again, then the rights: a change of any of them
// is either seen here or raises the version above the one in the session, so that the next request reloads it. The rows
// the caller read before the version prove neither. user and organization are used as they are when the service's
// OnAuthenticateUser returned them, since it can add fields, but with the organization's status of now.
//
// passwordId is the id of the password that was checked, or, with signedIn, the one of the session. When the user has a
// newer password by now, there is no session. passwordIdUnknown takes the password of now: a new password also raises the
// version, so a session without an id that the middleware let through was not made with an earlier one.
func (s *DxmSelf) makeSession(aepr *api.DXAPIEndPointRequest, userId int64, sessionKey string, user utils.JSON, organizationId int64,
	organizationUid string, organization utils.JSON, userOrganizationMemberships []any, signedIn bool, passwordId int64) (utils.JSON, error) {
	privilegeVersion, err := user_management.ModuleUserManagement.ReadOrInitUserPrivilegeVersion(aepr.Context, userId)
	if err != nil {
		return nil, refuseUnmadeSession(aepr, userId, signedIn, "ReadOrInitUserPrivilegeVersion", err)
	}
	currentUser, currentOrganization, ended, step, err := currentUserAndOrganization(aepr, userId, organizationId)
	if err != nil {
		return nil, refuseUnmadeSession(aepr, userId, signedIn, step, err)
	}
	if ended != nil {
		if signedIn {
			endStoredSession(aepr, userId, sessionKey)
		}
		return nil, aepr.WriteResponseAndNewErrorf(ended.status, ended.reason, "NOT_ERROR:%s", strings.TrimPrefix(ended.detail, "NOT_ERROR:"))
	}
	currentPasswordId, err := user_management.ModuleUserManagement.UserPasswordId(aepr.Context, &aepr.Log, userId)
	if err != nil {
		return nil, refuseUnmadeSession(aepr, userId, signedIn, "UserPasswordId", err)
	}
	if passwordId == passwordIdUnknown {
		passwordId = currentPasswordId
	}
	if passwordId < currentPasswordId {
		if signedIn {
			endStoredSession(aepr, userId, sessionKey)
			return nil, aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_EXPIRED", "NOT_ERROR:PASSWORD_CHANGED_AFTER_THE_SESSION_WAS_MADE")
		}
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
	}
	if signedIn || s.OnAuthenticateUser == nil {
		user = currentUser
		if currentOrganization != nil {
			organization = currentOrganization
		}
	} else if currentOrganization != nil {
		organization = maps.Clone(organization)
		organization["status"] = currentOrganization["status"]
	}

	sessionObject, allowed, err := s.RegenerateSessionObject(aepr, userId, sessionKey, user, organizationId, organizationUid, organization, userOrganizationMemberships)
	if err != nil {
		return nil, refuseUnmadeSession(aepr, userId, signedIn, regenerateFailedStep(allowed), err)
	}
	if !allowed {
		return nil, aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "USER_ROLE_PRIVILEGE_FORBIDDEN", "NOT_ERROR:USER_ROLE_PRIVILEGE_FORBIDDEN")
	}
	sessionObject["privilege_version"] = privilegeVersion
	sessionObject[sessionPasswordId] = passwordId
	if err = s.setMustChangePassword(sessionObject, currentUser); err != nil {
		return nil, refuseUnmadeSession(aepr, userId, signedIn, "setMustChangePassword", err)
	}
	return sessionObject, nil
}

// storeMadeSession stores the session of makeSession. It answers the request itself when it returns an error.
func storeMadeSession(aepr *api.DXAPIEndPointRequest, userId int64, sessionKey string, sessionObject utils.JSON, signedIn bool) error {
	ttl, err := sessionTTL()
	if err != nil {
		aepr.WriteResponseAsInternalServerError("SESSION_CONFIGURATION_INVALID", err)
		return err
	}
	if !signedIn {
		if err = storeSession(aepr.Context, sessionKey, sessionObject, ttl); err != nil {
			return refuseUnmadeSession(aepr, userId, signedIn, sessionStoreStep("Set"), err)
		}
		return nil
	}
	isStored, err := replaceStoredSession(aepr.Context, sessionKey, sessionObject, ttl)
	if err != nil {
		return refuseUnmadeSession(aepr, userId, signedIn, sessionStoreStep("SetXX"), err)
	}
	if !isStored {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_NOT_FOUND", "NOT_ERROR:SESSION_NOT_FOUND")
	}
	return nil
}

func refuseUnmadeSession(aepr *api.DXAPIEndPointRequest, userId int64, signedIn bool, step string, cause error) error {
	if signedIn {
		return refuseFailedSessionRefresh(aepr, userId, refreshCauseSessionNotMade, step, cause)
	}
	return refuseFailedSignIn(aepr, userId, step, cause)
}

// regenerateFailedStep names, for the log, what failed in RegenerateSessionObject: it returns allowed with a failure
// only when OnCreateSessionObject is what failed.
func regenerateFailedStep(allowed bool) string {
	if allowed {
		return "OnCreateSessionObject"
	}
	return "RegenerateSessionObject"
}

// refuseFailedSignIn answers 503 SESSION_CREATE_FAILED when the server could not make the session of a user who gave
// valid credentials. No session is stored. step, the call that failed, and cause go to the log only.
func refuseFailedSignIn(aepr *api.DXAPIEndPointRequest, userId int64, step string, cause error) error {
	err := newSessionServerFault("SESSION_CREATE_FAILED",
		"making the session of the user who signs in",
		"the server could not load the user's rights, or make or store the session",
		"start the sign-in again in a moment; "+nextWhenItKeepsFailing,
		fmt.Sprintf("user %d: %s", userId, step), cause)
	aepr.WriteResponseAsInternalServerError("SESSION_CREATE_FAILED", err)
	return err
}

// refuseFailedSessionRefresh answers 503 SESSION_REFRESH_FAILED when the server could not check whether the rights of a
// signed-in user changed, or could not reload the session after a change: the old session may hold a right that was
// taken away, so the request does not go on with it. The stored session stays as it is, at its old version, and the
// next request tries again. clientCause is one of the refreshCause texts. step, the call that failed, and cause go to
// the log only.
func refuseFailedSessionRefresh(aepr *api.DXAPIEndPointRequest, userId int64, clientCause string, step string, cause error) error {
	err := newSessionServerFault("SESSION_REFRESH_FAILED",
		"reloading the session and the rights of the signed-in user",
		clientCause,
		"send the request again in a moment, you are still signed in; "+nextWhenItKeepsFailing,
		fmt.Sprintf("user %d: %s", userId, step), cause)
	aepr.WriteResponseAsInternalServerError("SESSION_REFRESH_FAILED", err)
	return err
}

// isReadingPrivilege says whether the last part of the name of a privilege is one that only reads. In small letters it is
// the whole part, so that app-a.message.mark_as_read does not count; in capitals the end of it is enough.
func isReadingPrivilege(nameId string) bool {
	action := nameId[strings.LastIndex(nameId, ".")+1:]
	switch action {
	case "read", "list", "download":
		return true
	}
	return strings.HasPrefix(action, "read_by_") || strings.HasPrefix(action, "READ_BY_") ||
		strings.HasSuffix(action, "LIST") || strings.HasSuffix(action, "READ") || strings.HasSuffix(action, "DOWNLOAD")
}

func (s *DxmSelf) MiddlewareUserLoggedAndPrivilegeCheck(aepr *api.DXAPIEndPointRequest) (err error) {
	aepr.Log.Debugf("Middleware Start: %s", aepr.EndPoint.Uri)
	defer aepr.Log.Debugf("Middleware Done: %s", aepr.EndPoint.Uri)

	authHeader := utils.GetStringFromMapStringStringDefault(aepr.EffectiveRequestHeader, "Authorization", "")
	if authHeader == "" {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "", "NOT_ERROR:AUTHORIZATION_HEADER_NOT_FOUND")
	}

	const bearerSchema = "Bearer "
	if !strings.HasPrefix(authHeader, bearerSchema) {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "", "NOT_ERROR:INVALID_AUTHORIZATION_HEADER")
	}

	sessionKey := authHeader[len(bearerSchema):]

	sessionObject, err := SessionKeyToSessionObject(aepr, sessionKey)
	if err != nil {
		var serverFault *api.DXAPIError
		if errors.As(err, &serverFault) {
			aepr.WriteResponseAsInternalServerError(serverFault.Code, err)
			return err
		}
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnauthorized, "SESSION_EXPIRED", "NOT_ERROR:SESSION_EXPIRED")
		return nil
	}

	if sessionObject == nil {
		aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnauthorized, "SESSION_EXPIRED", "NOT_ERROR:SESSION_EXPIRED")
		return nil
	}

	// Check privilege version — refresh session if stale
	var sessionPrivilegeVersion int64
	if v, ok := sessionObject["privilege_version"]; ok {
		switch vt := v.(type) {
		case float64:
			sessionPrivilegeVersion = int64(vt)
		case int64:
			sessionPrivilegeVersion = vt
		default:
			sessionPrivilegeVersion = 0
		}
	}
	userId, _ := aepr.LocalData["user_id"].(int64)
	currentPrivilegeVersion, versionErr := user_management.ModuleUserManagement.ReadOrInitUserPrivilegeVersion(aepr.Context, userId)
	if versionErr != nil {
		return refuseFailedSessionRefresh(aepr, userId, refreshCauseVersionUnknown, "ReadOrInitUserPrivilegeVersion", versionErr)
	}
	if sessionPrivilegeVersion != currentPrivilegeVersion {
		organizationId, _ := aepr.LocalData["organization_id"].(int64)
		organizationUid, _ := aepr.LocalData["organization_uid"].(string)
		organization, _ := aepr.LocalData["organization"].(utils.JSON)
		userOrganizationMemberships, _ := aepr.LocalData["user_organization_memberships"].([]interface{})

		freshUser, freshOrganization, ended, step, fetchErr := currentUserAndOrganization(aepr, userId, organizationId)
		if fetchErr != nil {
			return refuseFailedSessionRefresh(aepr, userId, refreshCauseReloadFailed, step, fetchErr)
		}
		if ended != nil {
			endStoredSession(aepr, userId, sessionKey)
			aepr.WriteResponseAsErrorMessageNotLogged(ended.status, ended.reason, ended.detail)
			return nil
		}
		// A session without the id ends here when the user has a password: nothing says which one it was made with
		passwordId := max(passwordIdOfSession(sessionObject), 0)
		currentPasswordId, fetchErr := user_management.ModuleUserManagement.UserPasswordId(aepr.Context, &aepr.Log, userId)
		if fetchErr != nil {
			return refuseFailedSessionRefresh(aepr, userId, refreshCauseReloadFailed, "UserPasswordId", fetchErr)
		}
		if passwordId < currentPasswordId {
			endStoredSession(aepr, userId, sessionKey)
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusUnauthorized, "SESSION_EXPIRED", "NOT_ERROR:PASSWORD_CHANGED_AFTER_THE_SESSION_WAS_MADE")
			return nil
		}
		if freshOrganization != nil {
			organization = freshOrganization
		}

		newSessionObject, allowed, regenerateErr := s.RegenerateSessionObject(aepr, userId, sessionKey, freshUser, organizationId, organizationUid, organization, userOrganizationMemberships)
		if regenerateErr != nil {
			return refuseFailedSessionRefresh(aepr, userId, refreshCauseReloadFailed, regenerateFailedStep(allowed), regenerateErr)
		}
		newSessionObject["privilege_version"] = currentPrivilegeVersion
		newSessionObject[sessionPasswordId] = passwordId
		if err = s.setMustChangePassword(newSessionObject, freshUser); err != nil {
			return refuseFailedSessionRefresh(aepr, userId, refreshCausePasswordMark, "setMustChangePassword", err)
		}
		if allowed {
			isStored := false
			ttl, storeErr := sessionTTL()
			if storeErr == nil {
				isStored, storeErr = replaceStoredSession(aepr.Context, sessionKey, newSessionObject, ttl)
			}
			switch {
			case storeErr != nil:
				aepr.Log.Warnf("SESSION_NOT_STORED: the session of user %d with the new rights is not in the session store; "+
					"this request uses the new rights, and the next one loads them again: %v", userId, storeErr)
			case !isStored:
				aepr.Log.Infof("The session of user %d ended while this request loaded the new rights; it is not stored again", userId)
			default:
				aepr.Log.Infof("Privilege version stale for user %d (session=%d, current=%d), session refreshed", userId, sessionPrivilegeVersion, currentPrivilegeVersion)
			}
		} else {
			// OnCreateSessionObject has not run, so this object lacks the service's fields: the checks below use its
			// rights to refuse the request, and the stored session stays stale for the next request to refresh.
			aepr.Log.Infof("Privilege version stale for user %d (session=%d, current=%d), the new rights do not allow %s, session not stored", userId, sessionPrivilegeVersion, currentPrivilegeVersion, aepr.EndPoint.Uri)
		}
		sessionObject = newSessionObject
		aepr.LocalData["session_object"] = sessionObject
		aepr.LocalData["user"] = freshUser
	}

	// Enforce read-only for SUSPENDED organizations
	if sessionOrganization, ok := sessionObject["organization"].(utils.JSON); ok {
		sessionOrgStatus, _ := utils.GetStringFromKV(sessionOrganization, "status")
		if sessionOrgStatus == user_management.OrganizationStatusSuspended {
			if len(aepr.EndPoint.Privileges) > 0 && !slices.ContainsFunc(aepr.EndPoint.Privileges, isReadingPrivilege) {
				aepr.WriteResponseAsErrorMessageNotLogged(http.StatusForbidden, "ORGANIZATION_SUSPENDED", "ORGANIZATION_IS_SUSPENDED_READ_ONLY")
				return nil
			}
		}
	}

	if s.RefuseUntilPasswordChanged && len(aepr.EndPoint.Privileges) > 0 {
		mustChange, err := mustChangePassword(sessionObject)
		if err != nil {
			return refuseFailedSessionRefresh(aepr, userId, refreshCausePasswordMark, "mustChangePassword", err)
		}
		if mustChange {
			aepr.WriteResponseAsErrorMessageNotLogged(http.StatusForbidden, "PASSWORD_CHANGE_REQUIRED", "NOT_ERROR:THE_USER_MUST_CHANGE_THE_PASSWORD_FIRST")
			return nil
		}
	}

	userEffectivePrivilegeIds, err := utils.GetVFromKV[utils.JSON](sessionObject, "user_effective_privilege_ids")
	if err != nil {
		// fallback to map[string]int64 if it was stored that way (e.g., before serialized to JSON)
		userEffectivePrivilegeIdsMap, ok := sessionObject["user_effective_privilege_ids"].(map[string]int64)
		if !ok {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_EXPIRED", "NOT_ERROR:USER_EFFECTIVE_PRIVILEGE_IDS_NOT_FOUND")
		}
		userEffectivePrivilegeIds = make(utils.JSON)
		for k, v := range userEffectivePrivilegeIdsMap {
			userEffectivePrivilegeIds[k] = v
		}
	}

	err = s.CheckMaintenanceMode(aepr, userEffectivePrivilegeIds)
	if err != nil {
		return err
	}
	return nil
}

func (s *DxmSelf) MiddlewareRequestRateLimitCheck(aepr *api.DXAPIEndPointRequest) (err error) {
	rateLimitGroupNameId := aepr.EndPoint.RateLimitGroupNameId
	// Bypass when ""
	if rateLimitGroupNameId == "" {
		return nil
	}
	// The key is the client's address (rate_limit_key.go). X-Forwarded-For is read from the transport header only,
	// never from aepr.EffectiveRequestHeader: on an end-to-end encrypted endpoint that is the client's own payload
	// header, which no proxy writes (BUG-014).
	trustedProxies, err := rateLimitTrustedProxiesFromConfiguration()
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusInternalServerError, "", "RATE_LIMIT_TRUSTED_PROXIES_INVALID:%s", err.Error())
	}
	key := rateLimitClientKey(aepr.Request.RemoteAddr, aepr.Request.Header.Values("X-Forwarded-For"), trustedProxies)
	if key.Warning != "" && rateLimitWarnings.allow(key.Peer) {
		aepr.Log.Warn(key.Warning)
	}
	identifier := key.Key

	limiter := endpoint_rate_limiter.Manager.EndpointRateLimiter

	allowed, err := limiter.IsAllowed(aepr.Request.Context(), rateLimitGroupNameId, identifier)
	if err != nil {
		aepr.WriteResponseAsError(http.StatusInternalServerError, err)
		return err
	}
	w := *aepr.ResponseWriter
	if !allowed {
		// Get blocked status and remaining time if blocked
		blocked, remaining, _ := limiter.GetBlockedStatus(aepr.Request.Context(), rateLimitGroupNameId, identifier) // error discarded: IsAllowed above already succeeded on the same backend, so this call is virtually guaranteed to succeed; the worst case, Retry-After header is omitted and 429 is still returned
		if blocked {
			w.Header().Set("Retry-After", fmt.Sprintf("%d", int(remaining.Seconds())))
		}
		return aepr.WriteResponseAndNewErrorf(http.StatusTooManyRequests, "RATE_LIMIT_EXCEEDED", "NOT_ERROR:RATE_LIMIT_EXCEEDED")
	}

	// Add rate limit headers
	remaining, _ := limiter.GetRemainingAttempts(aepr.Request.Context(), rateLimitGroupNameId, identifier)
	w.Header().Set("X-RateLimit-Remaining", fmt.Sprintf("%d", remaining))

	// Call the actual handler
	return nil
}

func (s *DxmSelf) SelfLogout(aepr *api.DXAPIEndPointRequest) (err error) {
	sessionKey, ok := aepr.LocalData["session_key"].(string)
	if !ok {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "", "SESSION_KEY_IS_NOT_IN_REQUEST_PARAMETER")
	}
	if sessionKey == "" {
		return aepr.WriteResponseAndNewErrorf(http.StatusNotFound, "", "SESSION_KEY_IS_EMPTY")
	}
	err = deleteStoredSession(aepr.Context, sessionKey)
	if err != nil {
		err = newSessionServerFault("SESSION_DELETE_FAILED",
			"ending the session of the signed-in user",
			"the server could not delete the session from its session store",
			"send the request again in a moment, the session may still be open; "+nextWhenItKeepsFailing,
			sessionStoreStep("Delete"), err)
		aepr.WriteResponseAsInternalServerError("SESSION_DELETE_FAILED", err)
		return err
	}
	return nil
}

func (s *DxmSelf) SelfUpdateLanguage(aepr *api.DXAPIEndPointRequest) (err error) {
	// Get user ID from session
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}

	// Get language parameter
	_, language, err := aepr.GetParameterValueAsString("language")
	if err != nil {
		return err
	}

	// Validate language (only 'id' or 'en' allowed)
	if language != "id" && language != "en" {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "INVALID_LANGUAGE", "Language must be 'id' or 'en'")
	}

	// Update user language in database
	_, err = user_management.ModuleUserManagement.User.UpdateById(aepr.Context, &aepr.Log, userId, utils.JSON{
		"language": language,
	})
	if err != nil {
		return err
	}

	// Update session object with new language
	sessionKey, ok := aepr.LocalData["session_key"].(string)
	if !ok || sessionKey == "" {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "", "SESSION_KEY_IS_NOT_IN_REQUEST_PARAMETER")
	}

	// Get current session object
	sessionKeyTTLAsDuration, err := sessionTTL()
	if err != nil {
		aepr.WriteResponseAsInternalServerError("SESSION_CONFIGURATION_INVALID", err)
		return err
	}

	sessionObject, err := readStoredSession(aepr.Context, sessionKey, sessionKeyTTLAsDuration)
	if err != nil {
		return refuseFailedSessionRefresh(aepr, userId, refreshCauseLanguage, sessionStoreStep("GetEx"), err)
	}
	if sessionObject == nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_NOT_FOUND", "NOT_ERROR:SESSION_NOT_FOUND")
	}

	// Update language in session object
	sessionObject["language"] = language

	// Save updated session back to Redis
	isStored, err := replaceStoredSession(aepr.Context, sessionKey, sessionObject, sessionKeyTTLAsDuration)
	if err != nil {
		return refuseFailedSessionRefresh(aepr, userId, refreshCauseLanguage, sessionStoreStep("SetXX"), err)
	}
	if !isStored {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, "SESSION_NOT_FOUND", "NOT_ERROR:SESSION_NOT_FOUND")
	}

	// Update aepr.LocalData for immediate effect
	aepr.LocalData["language"] = language

	// Return success response
	responseBody := utils.JSON{
		"language": language,
		"message":  aepr.TranslateMessage("Language updated successfully"),
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, responseBody)
	return nil
}

func (s *DxmSelf) SelfPasswordChange(aepr *api.DXAPIEndPointRequest) (err error) {
	_, preKeyIndex, err := aepr.GetParameterValueAsString("i")
	if err != nil {
		return err
	}
	_, dataAsHexString, err := aepr.GetParameterValueAsString("d")
	if err != nil {
		return err
	}

	lvPayloadElements, _, _, err := user_management.ModuleUserManagement.PreKeyUnpack(aepr.Context, preKeyIndex, dataAsHexString)
	if err != nil {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "UNPACK_ERROR:%s", err.Error())
	}

	if len(lvPayloadElements) < 2 {
		return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity, "DATA_CORRUPT", "DATA_CORRUPT:PAYLOAD_LESS_THAN_2_ELEMENTS")
	}

	lvPayloadNewPassword := lvPayloadElements[0]
	lvPayloadOldPassword := lvPayloadElements[1]

	userPasswordNew := string(lvPayloadNewPassword.Value)
	userPasswordOld := string(lvPayloadOldPassword.Value)

	return changeOwnPassword(aepr, userPasswordNew, userPasswordOld)
}

func (s *DxmSelf) SelfPasswordChangeV2(aepr *api.DXAPIEndPointRequest) (err error) {
	_, userPasswordNew, err := aepr.GetParameterValueAsString("user_login_password_new")
	if err != nil {
		return err
	}
	_, userPasswordOld, err := aepr.GetParameterValueAsString("user_login_password_old")
	if err != nil {
		return err
	}

	return changeOwnPassword(aepr, userPasswordNew, userPasswordOld)
}

const passwordChangeOperation = "changing the password of the signed-in user"

// changeOwnPassword gives the signed-in user a new password and ends the other sessions of module/self of the user. The
// session of the request goes on.
func changeOwnPassword(aepr *api.DXAPIEndPointRequest, passwordNew string, passwordOld string) error {
	um := &user_management.ModuleUserManagement
	if um.OnUserFormatPasswordValidation != nil {
		if err := um.OnUserFormatPasswordValidation(passwordNew); err != nil {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnprocessableEntity,
				"INVALID_PASSWORD_FORMAT",
				"NOT_ERROR:INVALID_PASSWORD_FORMAT:DETAIL=%s", err.Error())
		}
	}

	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}

	err = databases.Manager.GetOrCreate(um.DatabaseNameId).Tx(aepr.Context, &aepr.Log, sql.LevelReadCommitted, func(tx *databases.DXDatabaseTx) (err error) {
		// Lock user row with FOR UPDATE — use tx, not aepr.Context
		_, _, err = um.User.TxShouldSelectOne(tx, nil, utils.JSON{
			"id": userId,
		}, nil, nil, "FOR UPDATE")
		if err != nil {
			return err
		}

		// Verify old password using tx
		verificationResult, err := withoutPasswordIsWrong(um.TxUserPasswordVerify(tx, userId, passwordOld))
		if err != nil {
			return err
		}

		if !verificationResult {
			return aepr.WriteResponseAndNewErrorf(http.StatusUnauthorized, base.MsgInvalidCredential, base.LogMsgNotErrorInvalidCredential)
		}

		err = um.TxUserPasswordCreate(tx, userId, passwordNew)
		if err != nil {
			return err
		}
		aepr.Log.Infof("User password changed")

		_, err = um.User.TxUpdateSimple(tx, utils.JSON{
			"must_change_password": false,
		}, utils.JSON{
			"id": userId,
		})
		if err != nil {
			return err
		}

		passwordId, err := um.TxUserPasswordId(tx, userId)
		if err != nil {
			return err
		}
		if err = keepSessionOfRequest(aepr, passwordId); err == nil {
			err = um.RaiseUserPrivilegeVersion(tx.Ctx, userId)
		}
		if err != nil {
			return newSessionServerFault("ACCESS_CHANGE_NOT_SAVED", passwordChangeOperation,
				"the server could not reach the live sessions, which would have gone on with the old password",
				"nothing was changed; send the request again in a moment; "+nextWhenItKeepsFailing,
				fmt.Sprintf("user %d: before the commit", userId), err)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// A session that was reloaded between the raise above and the commit saw the old password
	if err = um.RaiseUserPrivilegeVersion(aepr.Context, userId); err != nil {
		return newSessionServerFault("ACCESS_CHANGE_SAVED_SESSIONS_NOT_ENDED", passwordChangeOperation,
			"the server could not reach the live sessions just after it saved the new password",
			"the new password is saved, but another open session of the user may go on; change the password again in a moment, which ends it; "+nextWhenItKeepsFailing,
			fmt.Sprintf("user %d: after the commit", userId), err)
	}
	return nil
}

// keepSessionOfRequest writes the id of the new password in the stored session of the request. It runs before the commit:
// an id that is above the one in the database ends no session, also when the change is rolled back.
func keepSessionOfRequest(aepr *api.DXAPIEndPointRequest, passwordId int64) error {
	sessionKey, _ := aepr.LocalData["session_key"].(string)
	if sessionKey == "" || user_management.ModuleUserManagement.SessionRedis == nil {
		return nil
	}
	ttl, err := sessionTTL()
	if err != nil {
		return err
	}
	sessionObject, err := readStoredSession(aepr.Context, sessionKey, ttl)
	if err != nil {
		return errors.Wrap(err, sessionStoreStep("GetEx"))
	}
	if sessionObject == nil {
		return nil // it ended meanwhile
	}
	sessionObject[sessionPasswordId] = passwordId
	if _, err = replaceStoredSession(aepr.Context, sessionKey, sessionObject, ttl); err != nil {
		return errors.Wrap(err, sessionStoreStep("SetXX"))
	}
	return nil
}

func (s *DxmSelf) SelfAvatarUpdate(aepr *api.DXAPIEndPointRequest) (err error) {
	user, err := utils.GetVFromKV[utils.JSON](aepr.LocalData, "user")
	if err != nil {
		return err
	}
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	userUid, err := utils.GetStringFromKV(user, "uid")
	if err != nil {
		return err
	}
	filename := userUid + ".webp"

	err = s.Avatar.Update(aepr, filename, "")
	if err != nil {
		return err
	}

	_, err = user_management.ModuleUserManagement.User.UpdateById(aepr.Context, &aepr.Log, userId, utils.JSON{
		"is_avatar_exist": true,
	})
	if err != nil {
		return err
	}
	return nil
}

func (s *DxmSelf) SelfAvatarUpdateFileContentBase64(aepr *api.DXAPIEndPointRequest) (err error) {
	user, err := utils.GetVFromKV[utils.JSON](aepr.LocalData, "user")
	if err != nil {
		return err
	}
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	userUid, err := utils.GetStringFromKV(user, "uid")
	if err != nil {
		return err
	}
	filename := userUid + ".webp"

	_, fileContentBase64, err := aepr.GetParameterValueAsString("content_base64")
	if err != nil {
		return err
	}

	err = s.Avatar.Update(aepr, filename, fileContentBase64)
	if err != nil {
		return err
	}

	_, err = user_management.ModuleUserManagement.User.UpdateById(aepr.Context, &aepr.Log, userId, utils.JSON{
		"is_avatar_exist": true,
	})
	if err != nil {
		return err
	}
	return nil
}

// avatarNotFound answers 400 SELF_AVATAR_NOT_FOUND. The cause is in the error, which goes to the log.
func avatarNotFound(aepr *api.DXAPIEndPointRequest, cause error) error {
	return fmt.Errorf("%w: %w", aepr.WriteResponseAndNewErrorf(http.StatusBadRequest, "", "SELF_AVATAR_NOT_FOUND"), cause)
}

func (s *DxmSelf) SelfAvatarDownloadSource(aepr *api.DXAPIEndPointRequest) (err error) {
	user, err := utils.GetVFromKV[utils.JSON](aepr.LocalData, "user")
	if err != nil {
		return err
	}
	userUid, err := utils.GetStringFromKV(user, "uid")
	if err != nil {
		return err
	}
	filename := userUid + ".webp"
	err = s.Avatar.DownloadSource(aepr, filename)
	if err != nil {
		return avatarNotFound(aepr, err)
	}

	return nil
}

func (s *DxmSelf) SelfAvatarDownloadSmall(aepr *api.DXAPIEndPointRequest) (err error) {
	user, err := utils.GetVFromKV[utils.JSON](aepr.LocalData, "user")
	if err != nil {
		return err
	}
	userUid, err := utils.GetStringFromKV(user, "uid")
	if err != nil {
		return err
	}
	filename := userUid + ".webp"
	err = s.Avatar.DownloadProcessedImage(aepr, "small", filename)
	if err != nil {
		aepr.SuppressLogDump = true
		return avatarNotFound(aepr, err)
	}
	return nil
}

func (s *DxmSelf) SelfAvatarDownloadMedium(aepr *api.DXAPIEndPointRequest) (err error) {
	user, err := utils.GetVFromKV[utils.JSON](aepr.LocalData, "user")
	if err != nil {
		return err
	}
	userUid, err := utils.GetStringFromKV(user, "uid")
	if err != nil {
		return err
	}
	filename := userUid + ".webp"
	err = s.Avatar.DownloadProcessedImage(aepr, "medium", filename)
	if err != nil {
		aepr.SuppressLogDump = true
		return avatarNotFound(aepr, err)
	}
	return nil
}

func (s *DxmSelf) SelfAvatarDownloadBig(aepr *api.DXAPIEndPointRequest) (err error) {
	user, err := utils.GetVFromKV[utils.JSON](aepr.LocalData, "user")
	if err != nil {
		return err
	}
	userUid, err := utils.GetStringFromKV(user, "uid")
	if err != nil {
		return err
	}
	filename := userUid + ".webp"
	err = s.Avatar.DownloadProcessedImage(aepr, "big", filename)
	if err != nil {
		aepr.SuppressLogDump = true
		return avatarNotFound(aepr, err)
	}
	return nil
}

func (s *DxmSelf) SelfProfile(aepr *api.DXAPIEndPointRequest) (err error) {
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	_, user, err := user_management.ModuleUserManagement.User.ShouldGetById(aepr.Context, &aepr.Log, userId)
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{"data": utils.JSON{
		"user": user,
	}})
	return nil
}

// accountFieldNames are the columns of a user that say who the account is and whether it can be used. An administrator
// changes them (UserEdit, UserSuspend, UserActivate), or the library itself, never the user through the own profile.
var accountFieldNames = map[string]bool{
	"loginid":              true,
	"status":               true,
	"must_change_password": true,
	"loginid_sync_to":      true,
	"ldap_loginid":         true,
	"is_organic":           true,
	"is_avatar_exist":      true,
}

// dropAccountFields removes the accountFieldNames from data, in any letter case since the database ignores the case of
// a name, and also with the name of the table in front, and returns the names removed, as sent, sorted.
func dropAccountFields(data utils.JSON) []string {
	var dropped []string
	for k := range data {
		if accountFieldNames[strings.ToLower(k[strings.LastIndex(k, ".")+1:])] {
			dropped = append(dropped, k)
			delete(data, k)
		}
	}
	sort.Strings(dropped)
	return dropped
}

// SelfProfileEdit writes the fields of new to the row of the signed-in user. It ignores the columns that the library
// sets itself and the columns of the account (accountFieldNames), with a warning in the log, whatever the endpoint
// declares or passes through. Every other column is written: an endpoint declares only what a user may change.
func (s *DxmSelf) SelfProfileEdit(aepr *api.DXAPIEndPointRequest) (err error) {
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	_, newValues, err := aepr.GetParameterValueAsJSON("new")
	if err != nil {
		return err
	}
	if dropped := user_management.DropBuiltInRowFields(newValues); len(dropped) > 0 {
		aepr.Log.Warnf("SelfProfileEdit: ignored the built-in fields %v sent in new", dropped)
	}
	if dropped := dropAccountFields(newValues); len(dropped) > 0 {
		aepr.Log.Warnf("SelfProfileEdit: ignored the account fields %v sent in new: a user cannot change them through the own profile", dropped)
	}
	err = user_management.ModuleUserManagement.User.DoEdit(aepr, userId, newValues)
	if err != nil {
		return err
	}

	aepr.WriteResponseAsJSON(http.StatusOK, nil, nil)
	return nil
}

func (s *DxmSelf) RegisterFCMToken(aepr *api.DXAPIEndPointRequest) (err error) {
	_, applicationNameId, err := aepr.GetParameterValueAsString("application_nameid")
	if err != nil {
		return err
	}
	_, fcmToken, err := aepr.GetParameterValueAsString("fcm_token")
	if err != nil {
		return err
	}
	_, deviceType, err := aepr.GetParameterValueAsString("device_type")
	if err != nil {
		return err
	}
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	err = push_notification.ModulePushNotification.FCM.RegisterUserToken(aepr, applicationNameId, deviceType, userId, fcmToken)
	if err != nil {
		return err
	}

	return nil
}

func (s *DxmSelf) UnregisterFCMToken(aepr *api.DXAPIEndPointRequest) (err error) {
	_, applicationNameId, err := aepr.GetParameterValueAsString("application_nameid")
	if err != nil {
		return err
	}
	_, fcmToken, err := aepr.GetParameterValueAsString("fcm_token")
	if err != nil {
		return err
	}
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	err = push_notification.ModulePushNotification.FCM.UnregisterUserToken(aepr, applicationNameId, userId, fcmToken)
	if err != nil {
		return err
	}

	return nil
}

func (s *DxmSelf) ReregisterFCMToken(aepr *api.DXAPIEndPointRequest) (err error) {
	_, oldFcmToken, err := aepr.GetParameterValueAsString("old_fcm_token")
	if err != nil {
		return err
	}
	_, newFcmToken, err := aepr.GetParameterValueAsString("new_fcm_token")
	if err != nil {
		return err
	}
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	err = push_notification.ModulePushNotification.FCM.ReregisterUserToken(aepr, userId, oldFcmToken, newFcmToken)
	if err != nil {
		return err
	}

	return nil
}

func (s *DxmSelf) SelfUserMessagePagingListAll(aepr *api.DXAPIEndPointRequest) (err error) {
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	qb := user_management.ModuleUserManagement.UserMessage.NewTableSelectQueryBuilder()
	qb.Eq("user_id", userId)
	qb.OrderByDesc("id")
	err = user_management.ModuleUserManagement.UserMessage.DoRequestSearchPagingList(aepr, qb, nil)
	if err != nil {
		return err
	}
	return nil
}

func (s *DxmSelf) SelfUserMessageSearchPagingList(aepr *api.DXAPIEndPointRequest) (err error) {
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	qb := user_management.ModuleUserManagement.UserMessage.NewTableSelectQueryBuilder()
	qb.Eq("user_id", userId)
	qb.Eq("user_message_channel_type_id", 1)
	qb.OrderByDesc("id")
	err = user_management.ModuleUserManagement.UserMessage.DoRequestSearchPagingList(aepr, qb, nil)
	if err != nil {
		return err
	}
	return nil
}

func (s *DxmSelf) SelfUserMessageIsReadSetToTrue(aepr *api.DXAPIEndPointRequest) (err error) {
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	_, userMessageId, err := aepr.GetParameterValueAsInt64("user_message_id")
	if err != nil {
		return err
	}
	_, _, err = user_management.ModuleUserManagement.UserMessage.ShouldSelectOne(aepr.Context, &aepr.Log, nil, utils.JSON{
		"id":      userMessageId,
		"user_id": userId,
	}, nil, nil)
	if err != nil {
		return err
	}
	_, err = user_management.ModuleUserManagement.UserMessage.UpdateSimple(aepr.Context, utils.JSON{
		"is_read": true,
	}, utils.JSON{
		"id":      userMessageId,
		"user_id": userId,
	})
	if err != nil {
		return err
	}
	return nil
}

func (s *DxmSelf) SelfUserMessageIsReadSetToTrueByUid(aepr *api.DXAPIEndPointRequest) (err error) {
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	_, userMessageUid, err := aepr.GetParameterValueAsString("user_message_uid")
	if err != nil {
		return err
	}
	_, userMessage, err := user_management.ModuleUserManagement.UserMessage.ShouldGetByUidAuto(aepr.Context, &aepr.Log, userMessageUid)
	if err != nil {
		return err
	}
	// Verify the message belongs to the logged-in user
	messageUserId, ok := userMessage["user_id"].(int64)
	if !ok || messageUserId != userId {
		return aepr.WriteResponseAndNewErrorf(http.StatusForbidden, "",
			"USER_MESSAGE_NOT_FOUND_OR_NOT_OWNED")
	}
	_, err = user_management.ModuleUserManagement.UserMessage.UpdateSimple(aepr.Context, utils.JSON{
		"is_read": true,
	}, utils.JSON{
		"uid":     userMessageUid,
		"user_id": userId,
	})
	if err != nil {
		return err
	}
	return nil
}

func (s *DxmSelf) SelfUserMessageAllIsReadSetToTrue(aepr *api.DXAPIEndPointRequest) (err error) {
	userId, err := utils.GetInt64FromKV(aepr.LocalData, "user_id")
	if err != nil {
		return err
	}
	_, err = user_management.ModuleUserManagement.UserMessage.UpdateSimple(aepr.Context, utils.JSON{
		"is_read": true,
	}, utils.JSON{
		"user_id": userId,
	})
	if err != nil {
		return err
	}
	return nil
}

// SystemModeIsMaintenance says whether the system is in maintenance. It is false, with a warning in the log, when the
// global store does not answer, also with RefuseWhenSystemModeUnknown.
func (s *DxmSelf) SystemModeIsMaintenance(ctx context.Context) (isMaintenance bool) {
	isMaintenance, err := s.readSystemMode(ctx)
	if err != nil {
		s.warnSystemModeUnknown(&log.Log, "SystemModeIsMaintenance", err)
	}
	return isMaintenance
}

// readSystemMode reads the mode from the global store. A system without a mode is not in maintenance. An error is a
// store that did not answer or a value that is not JSON.
func (s *DxmSelf) readSystemMode(ctx context.Context) (isMaintenance bool, err error) {
	system, err := s.GlobalStoreRedis.Get(ctx, s.KeyGlobalStoreSystem)
	if err != nil {
		return false, err
	}
	mode, ok := system[s.KeyGlobalStoreSystemMode].(string)
	return ok && mode == s.ValueGlobalStoreSystemModeMaintenance, nil
}

// systemModeOrRefusal is readSystemMode for a request. When the mode cannot be read, it answers 503 SYSTEM_MODE_UNKNOWN
// and returns the error if RefuseWhenSystemModeUnknown is on; if not, the mode counts as normal.
func (s *DxmSelf) systemModeOrRefusal(aepr *api.DXAPIEndPointRequest) (isMaintenance bool, err error) {
	isMaintenance, err = s.readSystemMode(aepr.Context)
	if err == nil {
		return isMaintenance, nil
	}
	if !s.RefuseWhenSystemModeUnknown {
		s.warnSystemModeUnknown(&aepr.Log, "a request", err)
		return false, nil
	}
	err = newSessionServerFault("SYSTEM_MODE_UNKNOWN",
		"reading whether the system is in maintenance",
		"the server could not read the mode of the system from its global store",
		"send the request again in a moment; "+nextWhenItKeepsFailing,
		"GlobalStoreRedis.Get", err)
	aepr.WriteResponseAsInternalServerError("SYSTEM_MODE_UNKNOWN", err)
	return false, err
}

// systemModeWarnings limits the warning to one each minute for the requests and one for SystemModeIsMaintenance: each
// request reads the mode.
var systemModeWarnings = &rateLimitWarningThrottle{interval: time.Minute}

func (s *DxmSelf) warnSystemModeUnknown(l *log.DXLog, reader string, cause error) {
	if systemModeWarnings.allow(reader) {
		l.Warnf("SYSTEM_MODE_UNKNOWN: the global store did not give the mode of the system (key %q), so %s goes on as in normal mode, "+
			"also during maintenance; check the global store, or set RefuseWhenSystemModeUnknown to answer 503 instead; "+
			"this warning comes at most once a minute: %v", s.KeyGlobalStoreSystem, reader, cause)
	}
}

func (s *DxmSelf) SelfSystemModeIsMaintenance(aepr *api.DXAPIEndPointRequest) (err error) {
	isModeMaintenance, err := s.systemModeOrRefusal(aepr)
	if err != nil {
		return err
	}
	aepr.WriteResponseAsJSON(http.StatusOK, nil, utils.JSON{
		"value": isModeMaintenance,
	})
	return nil
}

func (s *DxmSelf) SelfSystemSetModeToMaintenance(aepr *api.DXAPIEndPointRequest) (err error) {
	err = s.GlobalStoreRedis.Set(aepr.Context, s.KeyGlobalStoreSystem, utils.JSON{
		s.KeyGlobalStoreSystemMode: s.ValueGlobalStoreSystemModeMaintenance,
	}, 0)
	if err != nil {
		return err
	}
	if s.OnSystemSetToModeMaintenance != nil {
		err = s.OnSystemSetToModeMaintenance(aepr.Context, &aepr.Log)
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *DxmSelf) SelfSystemSetModeToNormal(aepr *api.DXAPIEndPointRequest) (err error) {
	err = s.GlobalStoreRedis.Set(aepr.Context, s.KeyGlobalStoreSystem, utils.JSON{
		s.KeyGlobalStoreSystemMode: s.ValueGlobalStoreSystemModeNormal,
	}, 0)
	if err != nil {
		return err
	}
	if s.OnSystemSetToModeNormal != nil {
		err = s.OnSystemSetToModeNormal(aepr.Context, &aepr.Log)
		if err != nil {
			return err
		}
	}
	return nil
}

var ModuleSelf = DxmSelf{
	UserOrganizationMembershipType: user_management.UserOrganizationMembershipTypeMultipleOrganizationPerUser,
}
