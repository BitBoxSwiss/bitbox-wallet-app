include ../../android-env.mk.inc
include ../../env.mk.inc

# Use the installed Go toolchain instead of downloading another version.
export GOTOOLCHAIN := local

apk-debug:
	${MAKE} prepare-android
	cd BitBoxApp && ./gradlew assembleDebug testDebugUnitTest
# Creates signed release .apk and .aab.
assemble-release:
	./assemble_release.sh
	cd BitBoxApp/app/build/outputs/apk/release && cp app-release.apk BitBox-$(APP_VERSION)-android.apk
	cd BitBoxApp/app/build/outputs/bundle/release && cp app-release.aab BitBox-$(APP_VERSION)-android.aab
apk-lnalpha:
	${MAKE} prepare-android
	cd BitBoxApp && ./gradlew assembleLnalpha
deploy-debug:
	adb install -r ./BitBoxApp/app/build/outputs/apk/debug/app-debug.apk
deploy-ln:
	adb install -r ./BitBoxApp/app/build/outputs/apk/lnalpha/app-lnalpha.apk
clean:
	cd BitBoxApp && ./gradlew clean
prepare-android:
	cd ../.. && ${MAKE} check-go-vendor
	cd ../../ && ${MAKE} buildweb
	rm -rf BitBoxApp/app/src/main/assets/web
	mkdir -p BitBoxApp/app/src/main/assets/web
	cp -aR ../web/build/* BitBoxApp/app/src/main/assets/web/
	mkdir -p BitBoxApp/app/src/main/jniLibs/arm64-v8a
	mkdir -p BitBoxApp/app/src/main/jniLibs/armeabi-v7a
	mkdir -p BitBoxApp/app/src/main/jniLibs/x86
	mkdir -p BitBoxApp/app/src/main/jniLibs/x86_64
	cp ../../vendor/github.com/breez/breez-sdk-spark-go/breez_sdk_spark/lib/android-386/*.so BitBoxApp/app/src/main/jniLibs/x86/
	cp ../../vendor/github.com/breez/breez-sdk-spark-go/breez_sdk_spark/lib/android-aarch/*.so BitBoxApp/app/src/main/jniLibs/armeabi-v7a/
	cp ../../vendor/github.com/breez/breez-sdk-spark-go/breez_sdk_spark/lib/android-aarch64/*.so BitBoxApp/app/src/main/jniLibs/arm64-v8a/
	cp ../../vendor/github.com/breez/breez-sdk-spark-go/breez_sdk_spark/lib/android-amd64/*.so BitBoxApp/app/src/main/jniLibs/x86_64/
	cd ../../backend/mobileserver && ${MAKE} build-android
	cp ../../backend/mobileserver/mobileserver.aar BitBoxApp/mobileserver/
logcat:
	adb logcat -s \
		GoLog \
		bitboxapp \
		ActivityManager \
		InputDispatcher \
		libprocessgroup \
		SurfaceFlinger \
		WindowManager \
		Zygote
