# frozen_string_literal: true

require "json"
require "openssl"
require "uri"

module GetStream
  module VisionAgents
    # Where the acceleration router is, and who is calling it.
    #
    # There are three ways to say who that is, and which one a deployment takes is a property
    # of the deployment rather than a choice: a customer id for a router with nothing in front
    # of it, a key and secret for a process the customer runs, and a key and a user token for
    # anything acting on one person's behalf.
    class Backend
      URL_ENV = "STREAM_ACCELERATION_URL"
      # Holds this SDK to the hosted router in one region, such as us-east4.
      REGION_ENV = "STREAM_ACCELERATION_REGION"
      CUSTOMER_ENV = "STREAM_ACCELERATION_CUSTOMER_ID"
      API_KEY_ENV = "STREAM_API_KEY"
      API_SECRET_ENV = "STREAM_API_SECRET"
      AUTHENTICATE_ENV = "STREAM_ACCELERATION_AUTHENTICATE"
      # Stream's hosted router in the nearest healthy region, which is where a client goes when
      # nothing says otherwise.
      DEFAULT_URL = "https://accelerate.gcp.stream-io-api.com"
      API_KEY_PARAM = "api_key"
      WS_PROTOCOL = "stream-agents.v1"
      WS_AUTH_PROTOCOL_PREFIX = "stream-auth."
      # The shape of a region name, such as us-east4 or europe-west4. Only the shape is
      # checked: which regions are served is the hosted router's to say, so offering another
      # needs no release of this SDK.
      REGION = /\A[a-z]+-[a-z]+[0-9]+\z/
      # The rule the router holds usage categories to. A team is a category of its
      # own, team:<name>, which is why its name is shorter and has no ':'.
      TEAM_PREFIX = "team:"
      MAX_CATEGORIES = 10
      TEAM = /\A[A-Za-z0-9_.-]{1,59}\z/
      CATEGORY = /\A[A-Za-z0-9_.:-]{1,64}\z/

      # How long a token minted here lasts. Short, because it is minted per request and a
      # stolen one should stop working sooner than the credential behind it.
      TOKEN_VALIDITY = 60 * 60

      attr_reader :url, :customer_id, :api_key, :user_id, :user, :team, :usage_categories

      # Every argument falls back to the environment, so a process deployed next to a router
      # needs none of them.
      #
      # @param url [String] the router's base URL, then region, then STREAM_ACCELERATION_URL,
      #   then STREAM_ACCELERATION_REGION, then Stream's hosted router, so only a self-hosted or
      #   local router needs it.
      # @param region [String] holds this to the hosted router in one region, such as
      #   us-east4. It cannot be passed together with url.
      # @param customer_id [String] who the work is billed to, for a router that trusts the header.
      # @param api_key [String] the public half of a Stream credential.
      # @param api_secret [String] its secret, which is what makes this a backend.
      # @param token [String] a token minted for user_id to hold, in place of the secret.
      # @param user_id [String] the end user this acts for, if any.
      # @param authenticate [Boolean] whether the router sits behind Stream's proxy. On for the
      #   hosted router, in any region; anywhere else STREAM_ACCELERATION_AUTHENTICATE.
      # @param acting_for [String] the end user a server-side credential speaks for. Unlike
      #   user_id it keeps this backend's own credential; see #acting_for.
      # @param team [String] the customer's team the work is counted against, such as
      #   finance: 1 to 59 of A-Za-z0-9_.-.
      # @param usage_categories [Array<String>] the customer's own groupings the work is
      #   counted against, such as project:onboarding: each 1 to 64 of A-Za-z0-9_.:-, none
      #   starting team:, and at most 10 with the team. Kept sorted, each once. The team and
      #   the categories are signed into every token minted here. A token handed in
      #   carries the ones it was signed with, so neither can be passed with one.
      def initialize(url: nil, customer_id: nil, api_key: nil, api_secret: nil, token: nil,
                     user_id: nil, authenticate: nil, user: nil, acting_for: nil, region: nil,
                     team: nil, usage_categories: [])
        @url = locate(present(url), present(region)).chomp("/")
        @customer_id = customer_id || ENV.fetch(CUSTOMER_ENV, "")
        # Naming a customer is choosing how a router with nothing in front of it is reached,
        # and a key that happens to be in the environment does not overrule the choice.
        @api_key = api_key || (@customer_id.empty? ? ENV.fetch(API_KEY_ENV, "") : "")
        @token = token.to_s
        # A token handed in is the caller's answer to who they are, so an ambient secret does
        # not turn a client built for a user into a backend.
        @api_secret = api_secret || (@token.empty? ? ENV.fetch(API_SECRET_ENV, "") : "")
        @authenticate = if authenticate.nil?
                          flag(ENV.fetch(AUTHENTICATE_ENV, nil)) || hosted?(@url)
                        else
                          authenticate
                        end
        @user = user || {}
        @user_id = (user_id || @user["id"] || @user[:id]).to_s
        @acting_for = acting_for.to_s
        @team = present(team&.to_s)
        @usage_categories = Backend.checked_categories(@team, usage_categories)

        validate
      end

      # Whether this speaks for a process the customer runs rather than for a device.
      #
      # Only a server-side caller reaches the operations the spec does not mark client
      # accessible. Worth asking before a call rather than reading a 403 afterwards.
      def server_side?
        !@api_secret.empty? || (@api_key.empty? && !@customer_id.empty?)
      end

      def authenticate?
        @authenticate
      end

      # A backend acting for one end user, holding the token that proves it.
      #
      # A new backend rather than a change to this one, because a process usually holds both.
      def as_user(user, token)
        named = user.is_a?(Hash) ? user.transform_keys(&:to_s) : { "id" => user.to_s }
        raise ConfigurationError, "a user needs an id" if named["id"].to_s.empty?
        raise ConfigurationError, "there is no token for #{named["id"]} to hold" if token.to_s.empty?

        Backend.new(url: @url, customer_id: @customer_id, api_key: @api_key, api_secret: "",
                    token: token, user_id: named["id"], authenticate: @authenticate, user: named)
      end

      # This backend's own credential, speaking for one end user.
      #
      # Unlike #as_user no token is minted for the user, in any mode: the request is still the
      # server's, so what it writes is answered by the model rather than handed to a dispatch
      # worker. The user is named in the token's user_id claim.
      #
      # @deprecated Pass the user to the call instead, as the user_id: keyword of Client#get,
      #   #post, #put, #patch, #delete and #socket, and of Client#connections: one client
      #   serves every user, and each request names its own.
      def acting_for(user_id)
        acting(user_id)
      end

      # #acting_for, for Dispatch#answer: the response it creates, and the items read from it,
      # stay the writer's.
      #
      # @api private
      def acting(user_id)
        Backend.new(url: @url, customer_id: @customer_id, api_key: @api_key, api_secret: @api_secret,
                    token: @token, user_id: @user_id, authenticate: @authenticate, user: @user,
                    acting_for: user_id, team: @team, usage_categories: @usage_categories)
      end

      # What every request and socket handshake carries. Minted per read, so a client left
      # idle longer than a token lasts does not wake up holding an expired one.
      #
      # @param acting_for [String] the end user this one request speaks for, with this
      #   backend's own credential, as the acting_for: option does for every request. nil
      #   keeps that option's user; empty drops it.
      def headers(acting_for: nil)
        acting = acting_for.nil? ? @acting_for : acting_for.to_s
        { "Authorization" => "Bearer #{request_token(acting)}" }
      end

      # The JWT sent in Authorization: Bearer <jwt> (HTTP) and Sec-WebSocket-Protocol (WS).
      def request_token(acting = "")
        if @api_key.empty?
          claims = user_claims(acting).merge(app_id: @customer_id)
          claims[:team] = @team if @team
          claims[:usage_categories] = @usage_categories unless @usage_categories.empty?
          return Backend.unsigned(claims)
        end

        return @token unless @token.empty?

        sign(user_claims(acting))
      end

      # The kind and user a request is made as: the app acting for a user is a server naming the
      # user, a backend built for a user is that user, and neither is the app. The router hands an
      # end user's message to the app's dispatch worker and answers a server's with the model.
      def user_claims(acting)
        return { kind: "server", user_id: acting } unless acting.empty?
        return { kind: "authenticated", user_id: @user_id } unless @user_id.empty?

        { kind: "server" }
      end
      private :user_claims

      # The team, or ConfigurationError naming why the router would refuse it.
      def self.check_team(team)
        unless team.is_a?(String) && TEAM.match?(team)
          raise ConfigurationError, "team #{team.inspect} is not 1 to 59 characters of A-Z, a-z, 0-9, _ . and -"
        end

        team
      end

      # The usage category, or ConfigurationError naming why the router would refuse it.
      def self.check_category(category)
        unless category.is_a?(String) && CATEGORY.match?(category)
          raise ConfigurationError,
                "usage category #{category.inspect} is not 1 to 64 characters of A-Z, a-z, 0-9, _ . : and -"
        end
        # In any case, as the proxy reads it: Team:finance would be a second team.
        if category[0, TEAM_PREFIX.size].downcase == TEAM_PREFIX
          raise ConfigurationError, "usage category #{category.inspect} names a team: use team: for a team"
        end

        category
      end

      # The categories each once and sorted, as the proxy keeps them, or ConfigurationError
      # naming the entry the router would refuse.
      def self.checked_categories(team, categories)
        if categories.is_a?(String)
          raise ConfigurationError,
                "usage_categories is a list of categories, not the one string #{categories.inspect}"
        end

        kept = Array(categories).map { |category| check_category(category) }.uniq.sort.freeze
        check_team(team) unless team.nil?
        count = kept.size + (team.nil? ? 0 : 1)
        if count > MAX_CATEGORIES
          raise ConfigurationError, "at most #{MAX_CATEGORIES} usage categories, the team included; these are #{count}"
        end

        kept
      end

      # The WebSocket URL for a path on the router, including ?api_key= when using an API key.
      def socket_url(path)
        base = @url.sub(/\Ahttp/, "ws") + path
        return base if @api_key.empty?

        sep = base.include?("?") ? "&" : "?"
        "#{base}#{sep}#{URI.encode_www_form(API_KEY_PARAM => @api_key)}"
      end

      # A token for one end user to hold, naming their team and usage categories.
      #
      # The claims are fixed when it is signed, so a device holding it cannot move its own
      # work to another team or category. Needs the secret.
      def user_token(user_id, team: nil, usage_categories: [], validity: TOKEN_VALIDITY)
        if @api_secret.empty?
          raise ConfigurationError,
                "a user token is signed with the app's secret, which only a backend holds"
        end
        raise ConfigurationError, "a user token needs the user's id" if user_id.to_s.empty?
        unless validity.is_a?(Numeric) && validity >= 1
          raise ConfigurationError, "a user token has to be valid for at least one second"
        end

        checked_team = present(team)
        categories = Backend.checked_categories(checked_team, usage_categories)
        claims = { kind: "authenticated", user_id: user_id.to_s }
        claims[:team] = checked_team if checked_team
        claims[:usage_categories] = categories unless categories.empty?
        Backend.sign(claims, @api_secret, validity: validity.to_i)
      end

      # Builds an unsigned noauth JWT with alg unset ({"typ":"JWT"}) and an empty signature.
      def self.unsigned(claims)
        header = encode(JSON.generate({ typ: "JWT" }))
        payload = encode(JSON.generate(claims))
        "#{header}.#{payload}."
      end

      # Signs a Stream token: HS256 out of OpenSSL rather than a JWT gem, since issuing one
      # fixed kind of token is all this does.
      def self.sign(claims, secret, validity: TOKEN_VALIDITY)
        raise ConfigurationError, "a token cannot be signed without a secret" if secret.to_s.empty?

        issued = Time.now.to_i
        header = encode(JSON.generate({ alg: "HS256", typ: "JWT" }))
        payload = encode(JSON.generate({ iat: issued, exp: issued + validity }.merge(claims)))
        signing = "#{header}.#{payload}"
        "#{signing}.#{encode(OpenSSL::HMAC.digest("SHA256", secret, signing))}"
      end

      def self.encode(raw)
        [raw].pack("m0").tr("+/", "-_").delete("=")
      end

      # The hosted router held to one region: requests to it are served there and nowhere
      # else, even when that region is full or down.
      def self.region_url(name)
        raise ConfigurationError, "#{name.inspect} is not a region, such as us-east4" unless REGION.match?(name.to_s)

        "https://accelerate-#{name}.gcp.stream-io-api.com"
      end

      private

      # A URL or a region passed in beats either in the environment, and a URL beats a region
      # wherever both are found, except passed in together, where neither can be said to win.
      def locate(url, region)
        raise ConfigurationError, "pass a url or a region, not both" if url && region
        return url if url
        return Backend.region_url(region) if region

        from_env = present(ENV.fetch(URL_ENV, nil))
        return from_env if from_env

        region = present(ENV.fetch(REGION_ENV, nil))
        region ? Backend.region_url(region) : DEFAULT_URL
      end

      # Whether url is the hosted router, nearest or in some region, which is always behind the
      # proxy.
      def hosted?(url)
        return true if url == DEFAULT_URL

        name = url.delete_prefix("https://accelerate-")
        return false if name == url

        trimmed = name.delete_suffix(".gcp.stream-io-api.com")
        trimmed != name && REGION.match?(trimmed)
      end

      def validate
        if @authenticate && @api_key.empty?
          if @customer_id.empty? || ENV.fetch(API_KEY_ENV, "").empty?
            raise ConfigurationError,
                  "#{API_KEY_ENV} is not set: pass api_key or set the #{API_KEY_ENV} environment variable"
          end
          raise ConfigurationError, "#{API_KEY_ENV} is not read when a customer id is set: pass api_key"
        end
        if @api_key.empty? && @customer_id.empty?
          raise ConfigurationError,
                "who is calling is not set; pass customer_id or set #{CUSTOMER_ENV} for a router " \
                "that trusts one, or api_key with either api_secret or token"
        end
        if !@token.empty? && (@team || !@usage_categories.empty?)
          raise ConfigurationError,
                "a token handed in carries the team and usage categories it was signed with; " \
                "mint it with them instead"
        end
        return unless !@api_key.empty? && @api_secret.empty? && @token.empty?

        raise ConfigurationError,
              "#{API_SECRET_ENV} is not set: pass api_secret or set the #{API_SECRET_ENV} environment variable, " \
              "or pass a token minted with api_key"
      end

      # The token the proxy is given, which names a user where there is one: the proxy has no
      # header to read a backend's choice of user from. Acting for a user keeps the server's.
      def proxy_token(acting)
        return @token unless @token.empty?
        return sign(user_id: @user_id) unless @user_id.empty? || !acting.empty?

        sign(server: true)
      end

      # A token naming this backend's team and usage categories, each only when there is one.
      def sign(claims)
        claims[:team] = @team if @team
        claims[:usage_categories] = @usage_categories unless @usage_categories.empty?
        Backend.sign(claims, @api_secret)
      end

      # The team and categories as one list, the team as team:<name>.
      def named_categories
        (@usage_categories + (@team ? ["#{TEAM_PREFIX}#{@team}"] : [])).sort
      end

      def present(value)
        value.nil? || value.empty? ? nil : value
      end

      def flag(value)
        %w[1 true yes on].include?(value.to_s.downcase)
      end
    end
  end
end
