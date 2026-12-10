package persona.core.moduleapi

import java.io.File
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.jsonArray
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.jsonPrimitive
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertTrue
import org.junit.Test
import persona.core.contracts.JsonCodec
import persona.core.contracts.UIPlacementSnapshot
import persona.core.contracts.generated.UIPlacementAdoptRecommendation
import persona.core.contracts.generated.UIPlacementBucket
import persona.core.contracts.generated.UIPlacementClearOverride
import persona.core.contracts.generated.UIPlacementID
import persona.core.contracts.generated.UIPlacementLayout
import persona.core.contracts.generated.UIPlacementLeaf
import persona.core.contracts.generated.UIPlacementRecommendation
import persona.core.contracts.generated.UIPlacementRegionID
import persona.core.contracts.generated.UIPlacementScope
import persona.core.contracts.generated.UIPlacementSetVisibility
import persona.core.contracts.generated.UIPlacementVariantID
import persona.core.contracts.generated.UIPlacementVisibility

class UIPlacementProjectionTest {
    private val find = UIPlacementID("core/conversation.find")
    private val links = UIPlacementID("core/conversation.links")
    private val voice = UIPlacementID("module/voice/open")
    private val region = UIPlacementRegion(
        UIPlacementRegionID("core/conversation.header"),
        setOf(find, links, voice, UIPlacementID("core/conversation.new-action")),
        setOf("standard", "dense", "slim", "spacious").mapTo(mutableSetOf(), ::UIPlacementVariantID),
    )

    private val cases = JsonCodec.parseToJsonElement(
        File(System.getProperty("persona.repo.root"), "spec/fixtures/ui-placements/upgrades.json").readText(),
    ).jsonObject.getValue("cases").jsonArray.map { it.jsonObject }
    private val androidCase = cases.single {
        it.getValue("name").jsonPrimitive.content == "android_inherits_shared_leaves_and_its_own_form_factor"
    }

    private fun snapshot(case: JsonObject, recommendation: String): UIPlacementSnapshot {
        val input = case.getValue("input").jsonObject
        return UIPlacementSnapshot(
            JsonCodec.decodeFromJsonElement(UIPlacementLayout.serializer(), input.getValue("layout")),
            JsonCodec.decodeFromJsonElement(UIPlacementRecommendation.serializer(), input.getValue(recommendation)),
        )
    }

    @Test fun replaysAndroidViewsAcrossRecommendationUpgrades() {
        val checked = mutableSetOf<UIPlacementFormFactor>()
        for (case in cases) {
            for (view in case.getValue("expected").jsonObject.getValue("views").jsonArray.map { it.jsonObject }) {
                if (view.getValue("host").jsonPrimitive.content != "android") continue
                val expected = JsonCodec.decodeFromJsonElement(
                    UIPlacementBucket.serializer(), view.getValue("projection").jsonArray.single(),
                )
                val form = UIPlacementFormFactor.entries.single { it.layers.last() == expected.scope }
                checked.add(form)
                for (recommendation in listOf("before", "after")) {
                    val projection = snapshot(case, recommendation).project(region, form)
                    assertEquals("${expected.scope} after $recommendation", expected.entries, projection.entries)
                    assertEquals(expected.limit, projection.limit)
                    assertEquals(expected.variant, projection.variant)
                }
            }
        }
        assertEquals(UIPlacementFormFactor.entries.toSet(), checked)
    }

    @Test fun recommendationCanOfferAndroidWithoutAdoptingAnExistingIdOnIt() {
        val legacy = cases.single { it.getValue("name").jsonPrimitive.content == "existing_id_gets_its_first_phone_implementation" }
        val input = snapshot(legacy, "after")
        val androidRecommendation = input.recommendation.copy(baseline = input.recommendation.baseline.map { bucket ->
            bucket.copy(entries = bucket.entries?.map { entry ->
                entry.copy(binding = entry.binding?.let { it.copy(hosts = it.hosts + "android") })
            })
        })
        val taskRegion = region.copy(entries = setOf(UIPlacementID("core/conversation.tasks")))
        assertTrue(input.copy(recommendation = androidRecommendation).project(taskRegion, UIPlacementFormFactor.Compact).entries.isEmpty())
    }

    @Test fun appliesAllAcceptedLayersBeforeAnyOverride() {
        val input = snapshot(androidCase, "before")
        val form = UIPlacementFormFactor.Compact
        val layouts = (1..3).map { count ->
            input.layout.copy(baseline = input.layout.baseline.take(count), overrides = emptyList())
        } + (1..3).map { count -> input.layout.copy(overrides = input.layout.overrides.take(count)) }
        val limits = layouts.map { input.copy(layout = it).project(region, form).limit }
        assertEquals(listOf(1, 2, 3, 7, 8, 0), limits)
    }

    @Test fun unknownEntryAndVariantDoNotEnterTheAndroidProjection() {
        val input = snapshot(androidCase, "after")
        val knownVisibility = input.layout.copy(baseline = input.layout.baseline.map { bucket ->
            bucket.copy(entries = bucket.entries?.map { entry ->
                if (entry.id == voice) entry.copy(visibility = UIPlacementVisibility.Pinned) else entry
            })
        }, overrides = input.layout.overrides.map { bucket ->
            if (bucket.scope == UIPlacementFormFactor.Compact.layers.last()) bucket.copy(variant = UIPlacementVariantID("future"))
            else bucket
        })
        val projection = input.copy(layout = knownVisibility).project(region.copy(entries = region.entries - voice), UIPlacementFormFactor.Compact)
        assertEquals(listOf(links, find), projection.entries.map { it.id })
        assertEquals(UIPlacementVariantID("dense"), projection.variant)
    }

    @Test fun visibilityEditsAndResetAddressOnlyTheirOwnAndroidScope() {
        val input = snapshot(androidCase, "before")
        val phone = requireNotNull(input.visibilityTarget(region, UIPlacementFormFactor.Compact, find))
        val tablet = requireNotNull(input.visibilityTarget(region, UIPlacementFormFactor.Regular, find))
        val compactScope = UIPlacementScope("android:compact")
        val regularScope = UIPlacementScope("android:regular")
        assertEquals(compactScope, (phone.change(UIPlacementVisibility.Hidden).patch(input).operations.single() as UIPlacementSetVisibility).target.scope)
        assertEquals(regularScope, (tablet.change(UIPlacementVisibility.More).patch(input).operations.single() as UIPlacementSetVisibility).target.scope)
        assertTrue(phone.hasOverride)
        val reset = phone.change(null).patch(input).operations.single() as UIPlacementClearOverride
        assertEquals(compactScope, reset.target.scope)
        assertEquals(UIPlacementLeaf.Visibility, reset.leaf)
        val iosOnly = input.copy(layout = input.layout.copy(overrides = input.layout.overrides.filter { it.scope.raw == "ios:compact" }))
        assertFalse(requireNotNull(iosOnly.visibilityTarget(region, UIPlacementFormFactor.Compact, find)).hasOverride)
    }

    @Test fun missingAndroidBindingConfirmsOnlyTheDestinationLayerBeforeSettingVisibility() {
        val input = snapshot(androidCase, "before")
        val legacy = input.copy(layout = input.layout.copy(baseline = emptyList(), overrides = emptyList()))
        val phone = requireNotNull(legacy.visibilityTarget(region, UIPlacementFormFactor.Compact, find))
        val operations = phone.change(UIPlacementVisibility.Pinned).patch(legacy).operations
        val adoption = operations[0] as UIPlacementAdoptRecommendation
        val visibility = operations[1] as UIPlacementSetVisibility
        assertEquals(visibility.target, adoption.confirmed.single().target)
        assertEquals(UIPlacementScope("android:compact"), visibility.target.scope)
        assertEquals(UIPlacementLeaf.Binding, adoption.confirmed.single().leaf)
    }
}
