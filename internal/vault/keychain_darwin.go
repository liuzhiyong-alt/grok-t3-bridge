// Package vault 通过系统钥匙串保存凭据，不传入命令行或网页。
package vault

/*
#cgo CFLAGS: -x objective-c -fobjc-arc
#cgo LDFLAGS: -framework Security -framework Foundation -framework AppKit
#import <Security/Security.h>
#import <AppKit/AppKit.h>

// item 使用当前用户登录钥匙串，按用途隔离。
static NSMutableDictionary* item(const char* key) {
 return [@{(__bridge id)kSecClass:(__bridge id)kSecClassGenericPassword,
 (__bridge id)kSecAttrService:@"app.grokt3.bridge",(__bridge id)kSecAttrAccount:@(key)} mutableCopy];
}
// load 返回复制后的 UTF8 文本，空项与钥匙串访问失败分开处理。
static char* load(const char* key) {
 @autoreleasepool {
 NSMutableDictionary *q=item(key);q[(__bridge id)kSecReturnData]=@YES;
 CFTypeRef value=NULL;OSStatus s=SecItemCopyMatching((__bridge CFDictionaryRef)q,&value);
 if(s==errSecItemNotFound)return strdup("");
 if(s!=0)return NULL;
 NSData *d=CFBridgingRelease(value);
 return strdup([[[NSString alloc]initWithData:d encoding:NSUTF8StringEncoding] UTF8String]);
 }
}
// save 优先原地更新，避免删除旧值后无法重建。
static int save(const char* key,const char* value) {
 @autoreleasepool {
 NSMutableDictionary *q=item(key);
 if(!value){OSStatus s=SecItemDelete((__bridge CFDictionaryRef)q);return s==errSecItemNotFound?0:s;}
 NSDictionary *v=@{(__bridge id)kSecValueData:[@(value) dataUsingEncoding:NSUTF8StringEncoding]};
 OSStatus s=SecItemUpdate((__bridge CFDictionaryRef)q,(__bridge CFDictionaryRef)v);
 if(s==errSecItemNotFound){[q addEntriesFromDictionary:v];return SecItemAdd((__bridge CFDictionaryRef)q,NULL);}
 return s;
 }
}
// prompt 仅在 AppKit 主线程收集敏感输入。
static char* prompt(const char* label) {
 NSAlert* a=[NSAlert new];a.messageText=@(label);
 NSSecureTextField* field=[[NSSecureTextField alloc]initWithFrame:NSMakeRect(0,0,380,26)];
 a.accessoryView=field;[a addButtonWithTitle:@"继续"];[a addButtonWithTitle:@"取消"];
 a.window.initialFirstResponder=field;
 if([a runModal]!=NSAlertFirstButtonReturn)return NULL;
 return strdup(field.stringValue.UTF8String);
}
// confirm 让用户核实会产生外部操作或丢弃本机记录的动作。
static int confirm(const char* label) {
 NSAlert* a=[NSAlert new];a.messageText=@"Grok T3 Bridge";a.informativeText=@(label);
 [a addButtonWithTitle:@"取消"];[a addButtonWithTitle:@"确认"];
 return [a runModal]==NSAlertSecondButtonReturn;
}
*/
import "C"
import (
	"encoding/json"
	"errors"
	"unsafe"
)

// Get 只读取指定用途的凭据，未配置时保持零值。
func Get(key string, v any) error {
	k := C.CString(key)
	defer C.free(unsafe.Pointer(k))
	p := C.load(k)
	if p == nil {
		return errors.New("钥匙串不可用")
	}
	defer C.free(unsafe.Pointer(p))
	if s := C.GoString(p); s != "" {
		return json.Unmarshal([]byte(s), v)
	}
	return nil
}

// Set 写入凭据，nil 表示明确撤销。
func Set(key string, v any) error {
	k := C.CString(key)
	defer C.free(unsafe.Pointer(k))
	var p *C.char
	if v != nil {
		raw, e := json.Marshal(v)
		if e != nil {
			return e
		}
		p = C.CString(string(raw))
		defer C.free(unsafe.Pointer(p))
	}
	if C.save(k, p) != 0 {
		return errors.New("钥匙串写入失败")
	}
	return nil
}

// Prompt 由主线程调用，取消时返回空字符串。
func Prompt(label string) string {
	l := C.CString(label)
	defer C.free(unsafe.Pointer(l))
	s := C.prompt(l)
	if s == nil {
		return ""
	}
	defer C.free(unsafe.Pointer(s))
	return C.GoString(s)
}

// Confirm 在主线程要求用户确认敏感的本机操作。
func Confirm(label string) bool {
	l := C.CString(label)
	defer C.free(unsafe.Pointer(l))
	return C.confirm(l) != 0
}
