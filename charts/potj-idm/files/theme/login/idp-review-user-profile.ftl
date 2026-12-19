<#import "template.ftl" as layout>
<#-- The first sign-in through a municipality's IdP was refused: the IdP sent
     no e-mail address, or one outside the municipality's domains (realm.yaml,
     "potj first sign-in"). In Keycloak this is the page to review your
     profile; here it has no form on purpose, as nothing can be corrected on
     it. Laid out like error.ftl. -->
<@layout.registrationLayout displayMessage=false showPageTitle=false; section>
    <#if section = "form">
        <#assign email = (user.email)!"">
        <div id="kc-error-message">
            <#if email?has_content>
                <@layout.kikMessage type="warning" summary=msg("kikIdpEmailRefused", email) />
            <#else>
                <@layout.kikMessage type="warning" summary=msg("kikIdpEmailMissing") />
            </#if>
        </div>
    <#elseif section = "buttons">
        <#if client?? && client.baseUrl?has_content>
            <a class="pat-button default" id="backToApplication" href="${client.baseUrl}">${msg("backToApplication")}</a>
        </#if>
    </#if>
</@layout.registrationLayout>
