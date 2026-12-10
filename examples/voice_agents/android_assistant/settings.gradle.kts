pluginManagement {
    repositories {
        google()
        mavenCentral()
        gradlePluginPortal()
    }
}

dependencyResolutionManagement {
    repositoriesMode.set(RepositoriesMode.FAIL_ON_PROJECT_REPOS)
    repositories {
        google()
        mavenCentral()
        // Stream publishes its Android SDKs here; Maven Central stops at the older releases.
        maven("https://stream-io-repo.com") {
            content { includeGroup("io.getstream") }
        }
    }
}

rootProject.name = "android-assistant"

// The SDK as it is in this checkout, not a published one.
includeBuild("../../../sdks/kotlin") {
    dependencySubstitution {
        substitute(module("io.getstream:stream-agents-android-core")).using(project(":core"))
        substitute(module("io.getstream:stream-agents-android-voice")).using(project(":voice"))
        substitute(module("io.getstream:stream-agents-android-ui")).using(project(":ui"))
        substitute(module("io.getstream:stream-agents-android-openui")).using(project(":openui"))
        substitute(module("io.getstream:stream-agents-android-a2ui")).using(project(":a2ui"))
    }
}

include(":app")
